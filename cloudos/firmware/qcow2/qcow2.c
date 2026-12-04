#include "qcow2.h"

#define QCOW_MAGIC UINT32_C(0x514649fb)
#define QCOW_V2_HEADER_SIZE 72u
#define QCOW_V3_HEADER_SIZE 104u
#define QCOW_OFFSET_MASK UINT64_C(0x00fffffffffffe00)
#define QCOW_COPIED (UINT64_C(1) << 63)
#define QCOW_ZERO UINT64_C(1)
#define QCOW_BITMAPS (UINT64_C(1) << 0)
#define QCOW_RAW_EXTERNAL_DATA (UINT64_C(1) << 1)
#define QCOW_BACKING_FORMAT UINT32_C(0xe2792aca)
#define QCOW_BITMAPS_EXTENSION UINT32_C(0x23852875)
#define QCOW_ENCRYPTION_HEADER UINT32_C(0x0537be77)
#define QCOW_EXTERNAL_DATA UINT32_C(0x44415441)

static uint64_t read_be(const unsigned char *bytes, size_t len)
{
    uint64_t value = 0;

    for (size_t index = 0; index < len; ++index) {
        value = (value << 8) | bytes[index];
    }
    return value;
}

static int in_range(uint64_t offset, uint64_t len, uint64_t limit)
{
    return offset <= limit && len <= limit - offset;
}

static int overlaps(uint64_t first, uint64_t first_len,
                    uint64_t second, uint64_t second_len)
{
    if (first <= second) {
        return second - first < first_len;
    }
    return first - second < second_len;
}

static int valid_extent(uint64_t offset, uint64_t len,
                        uint64_t cluster_size, uint64_t file_size)
{
    return offset >= cluster_size && (offset & (cluster_size - 1)) == 0 &&
           in_range(offset, len, file_size);
}

static int outside_tables(const cq_disk *disk, uint64_t offset, uint64_t cluster_size)
{
    return !overlaps(offset, cluster_size, disk->l1_offset, disk->l1_bytes) &&
           !overlaps(offset, cluster_size, disk->refcount_offset, disk->refcount_bytes);
}

static int read_entry(const cq_disk *disk, uint64_t offset, uint64_t *entry)
{
    unsigned char bytes[8];

    if (disk->fetch(disk->ctx, offset, bytes, sizeof(bytes)) != 0) {
        return -1;
    }
    *entry = read_be(bytes, sizeof(bytes));
    return 0;
}

static int lookup_refcount(const cq_disk *disk, uint64_t offset, int copied,
                           uint64_t *refcount_block)
{
    const uint64_t cluster_size = UINT64_C(1) << disk->cluster_bits;
    const unsigned int index_bits = disk->cluster_bits + 3 - disk->refcount_order;
    const uint64_t entries = UINT64_C(1) << index_bits;
    const uint64_t cluster = offset >> disk->cluster_bits;
    const uint64_t table_index = cluster >> index_bits;
    const uint64_t bit = (cluster & (entries - 1)) << disk->refcount_order;
    const size_t len = disk->refcount_order < 3 ? 1 : (size_t)1 << (disk->refcount_order - 3);
    unsigned char bytes[8];
    uint64_t block, count;

    if (table_index >= disk->refcount_bytes / 8 ||
        read_entry(disk, disk->refcount_offset + table_index * 8, &block) != 0 ||
        !valid_extent(block, cluster_size, cluster_size, disk->file_size) ||
        !outside_tables(disk, block, cluster_size) ||
        disk->fetch(disk->ctx, block + (bit >> 3), bytes, len) != 0) {
        return -1;
    }
    count = read_be(bytes, len);
    if (disk->refcount_order < 3) {
        count = (count >> (bit & 7)) & ((1u << (1u << disk->refcount_order)) - 1);
    }
    if (count == 0 || (copied && count != 1)) {
        return -1;
    }
    *refcount_block = block;
    return 0;
}

static int check_refcount(const cq_disk *disk, uint64_t offset, int copied,
                          uint64_t *refcount_block)
{
    uint64_t block_for_block;

    if (lookup_refcount(disk, offset, copied, refcount_block) != 0) {
        return -1;
    }
    if (*refcount_block != offset &&
        (lookup_refcount(disk, *refcount_block, 0, &block_for_block) != 0 ||
         block_for_block == offset)) {
        return -1;
    }
    return 0;
}

static int valid_mapping(const cq_disk *disk, uint64_t offset, uint64_t len,
                         uint64_t cluster_size, int copied, uint64_t *refcount_block)
{
    return valid_extent(offset, len, cluster_size, disk->file_size) &&
           outside_tables(disk, offset, cluster_size) &&
           check_refcount(disk, offset, copied, refcount_block) == 0 &&
           *refcount_block != offset;
}

static int valid_basename(const char *name, size_t len)
{
    if (len == 0 || name[len - 1] == '.') {
        return 0;
    }
    for (size_t index = 0; index < len; ++index) {
        unsigned char byte = (unsigned char)name[index];

        if (!((byte >= 'a' && byte <= 'z') || (byte >= 'A' && byte <= 'Z') ||
              (byte >= '0' && byte <= '9') || byte == '.' || byte == '_' || byte == '-')) {
            return 0;
        }
    }
    return 1;
}

static int check_extensions(cq_read_at fetch, void *ctx, uint64_t cursor,
                            uint64_t end, int has_backing)
{
    static const unsigned char qcow2_name[] = {'q', 'c', 'o', 'w', '2'};
    int found_format = 0;

    while (cursor < end) {
        unsigned char extension[8];
        uint64_t type, len, padded;

        if (!in_range(cursor, sizeof(extension), end) ||
            fetch(ctx, cursor, extension, sizeof(extension)) != 0) {
            return -1;
        }
        type = read_be(extension, 4);
        len = read_be(extension + 4, 4);
        if (type == 0) {
            return len == 0 ? 0 : -1;
        }
        cursor += sizeof(extension);
        padded = (len + 7) & ~UINT64_C(7);
        if (!in_range(cursor, padded, end) || type == QCOW_EXTERNAL_DATA ||
            type == QCOW_ENCRYPTION_HEADER || type == QCOW_BITMAPS_EXTENSION) {
            return -1;
        }
        if (type == QCOW_BACKING_FORMAT) {
            unsigned char format[sizeof(qcow2_name)];

            if (!has_backing || found_format || len != sizeof(format) ||
                fetch(ctx, cursor, format, sizeof(format)) != 0) {
                return -1;
            }
            for (size_t index = 0; index < sizeof(format); ++index) {
                if (format[index] != qcow2_name[index]) {
                    return -1;
                }
            }
            found_format = 1;
        }
        cursor += padded;
    }
    return 0;
}

int cq_open(cq_disk *disk, cq_read_at fetch, void *ctx, uint64_t file_size)
{
    unsigned char header[QCOW_V3_HEADER_SIZE];
    uint64_t version, cluster_bits, cluster_size, virtual_size, l1_count;
    uint64_t header_len = QCOW_V2_HEADER_SIZE;
    uint64_t backing_offset, backing_len, extensions_end;
    uint64_t refcount_block, refcount_order = 4;

    if (disk == NULL) {
        return -1;
    }
    disk->fetch = NULL;
    disk->parent = NULL;
    disk->virtual_size = 0;
    disk->backing_name[0] = '\0';

    if (fetch == NULL || file_size < QCOW_V2_HEADER_SIZE ||
        fetch(ctx, 0, header, QCOW_V2_HEADER_SIZE) != 0 ||
        read_be(header, 4) != QCOW_MAGIC) {
        return -1;
    }
    version = read_be(header + 4, 4);
    cluster_bits = read_be(header + 20, 4);
    virtual_size = read_be(header + 24, 8);
    l1_count = read_be(header + 36, 4);
    if ((version != 2 && version != 3) || cluster_bits < 9 || cluster_bits > 21 ||
        virtual_size == 0 || read_be(header + 32, 4) != 0 ||
        read_be(header + 60, 4) != 0 || read_be(header + 64, 8) != 0) {
        return -1;
    }
    cluster_size = UINT64_C(1) << cluster_bits;
    if (file_size < cluster_size || ((virtual_size - 1) >> (2 * cluster_bits - 3)) >= l1_count) {
        return -1;
    }

    if (version == 3) {
        if (fetch(ctx, QCOW_V2_HEADER_SIZE, header + QCOW_V2_HEADER_SIZE,
                  QCOW_V3_HEADER_SIZE - QCOW_V2_HEADER_SIZE) != 0 ||
            read_be(header + 72, 8) != 0 ||
            (read_be(header + 88, 8) & (QCOW_BITMAPS | QCOW_RAW_EXTERNAL_DATA)) != 0) {
            return -1;
        }
        refcount_order = read_be(header + 96, 4);
        header_len = read_be(header + 100, 4);
        if (refcount_order > 6 || header_len < QCOW_V3_HEADER_SIZE ||
            header_len > cluster_size || (header_len & 7) != 0) {
            return -1;
        }
        if (header_len > QCOW_V3_HEADER_SIZE) {
            unsigned char compression;

            if (fetch(ctx, QCOW_V3_HEADER_SIZE, &compression, 1) != 0 || compression != 0) {
                return -1;
            }
        }
    }

    disk->l1_offset = read_be(header + 40, 8);
    disk->l1_bytes = l1_count * 8;
    disk->refcount_offset = read_be(header + 48, 8);
    disk->refcount_bytes = read_be(header + 56, 4) * cluster_size;
    if (disk->refcount_bytes == 0 ||
        !valid_extent(disk->l1_offset, disk->l1_bytes, cluster_size, file_size) ||
        !valid_extent(disk->refcount_offset, disk->refcount_bytes, cluster_size, file_size) ||
        overlaps(disk->l1_offset, disk->l1_bytes, disk->refcount_offset, disk->refcount_bytes)) {
        return -1;
    }

    backing_offset = read_be(header + 8, 8);
    backing_len = read_be(header + 16, 4);
    extensions_end = cluster_size;
    if (backing_offset != 0) {
        if (backing_offset < header_len || backing_len == 0 ||
            backing_len >= sizeof(disk->backing_name) ||
            !in_range(backing_offset, backing_len, cluster_size)) {
            return -1;
        }
        extensions_end = backing_offset;
    }
    if (check_extensions(fetch, ctx, header_len, extensions_end, backing_offset != 0) != 0) {
        return -1;
    }

    disk->file_size = file_size;
    disk->cluster_bits = (unsigned int)cluster_bits;
    disk->version = (unsigned int)version;
    disk->refcount_order = (unsigned int)refcount_order;
    disk->ctx = ctx;
    disk->fetch = fetch;
    if (check_refcount(disk, 0, 0, &refcount_block) != 0 ||
        check_refcount(disk, disk->l1_offset, 0, &refcount_block) != 0 ||
        check_refcount(disk, disk->refcount_offset, 0, &refcount_block) != 0) {
        disk->fetch = NULL;
        return -1;
    }
    if (backing_offset != 0) {
        if (fetch(ctx, backing_offset, disk->backing_name, (size_t)backing_len) != 0 ||
            !valid_basename(disk->backing_name, (size_t)backing_len)) {
            disk->backing_name[0] = '\0';
            disk->fetch = NULL;
            return -1;
        }
        disk->backing_name[backing_len] = '\0';
    }

    disk->virtual_size = virtual_size;
    return 0;
}

enum mapping_kind {
    MAP_INVALID = -1,
    MAP_HOLE,
    MAP_ZERO,
    MAP_DATA,
};

static enum mapping_kind map_cluster(const cq_disk *disk, uint64_t offset, uint64_t *host)
{
    const uint64_t cluster_size = UINT64_C(1) << disk->cluster_bits;
    const uint64_t l2_entries = cluster_size / 8;
    const uint64_t guest_cluster = offset >> disk->cluster_bits;
    const uint64_t l1_index = guest_cluster >> (disk->cluster_bits - 3);
    const uint64_t l2_index = guest_cluster & (l2_entries - 1);
    const uint64_t l2_flags = QCOW_COPIED | (disk->version == 3 ? QCOW_ZERO : 0);
    const uint64_t in_cluster = offset & (cluster_size - 1);
    uint64_t entry, l2_offset, data_offset, data_bytes;
    uint64_t l1_block, l2_block, data_block;

    if (l1_index >= disk->l1_bytes / 8 ||
        check_refcount(disk, disk->l1_offset + l1_index * 8, 0, &l1_block) != 0 ||
        read_entry(disk, disk->l1_offset + l1_index * 8, &entry) != 0) {
        return MAP_INVALID;
    }
    if (entry == 0) {
        return MAP_HOLE;
    }
    l2_offset = entry & QCOW_OFFSET_MASK;
    if ((entry & ~(QCOW_OFFSET_MASK | QCOW_COPIED)) != 0 ||
        l2_offset == l1_block ||
        !valid_mapping(disk, l2_offset, cluster_size, cluster_size,
                       (entry & QCOW_COPIED) != 0, &l2_block) ||
        read_entry(disk, l2_offset + l2_index * 8, &entry) != 0) {
        return MAP_INVALID;
    }
    if (entry == 0) {
        return MAP_HOLE;
    }
    data_offset = entry & QCOW_OFFSET_MASK;
    data_bytes = disk->virtual_size - (offset - in_cluster);
    if (data_bytes > cluster_size || (entry & QCOW_ZERO) != 0) {
        data_bytes = cluster_size;
    }
    if ((entry & ~(QCOW_OFFSET_MASK | l2_flags)) != 0 ||
        (data_offset == 0 && (entry & QCOW_COPIED) != 0) ||
        (data_offset != 0 && (data_offset == l2_offset ||
                              data_offset == l1_block || data_offset == l2_block ||
                              !valid_mapping(disk, data_offset, data_bytes, cluster_size,
                                             (entry & QCOW_COPIED) != 0, &data_block) ||
                              data_block == l2_offset))) {
        return MAP_INVALID;
    }
    if ((entry & QCOW_ZERO) != 0) {
        return MAP_ZERO;
    }
    *host = data_offset + in_cluster;
    return MAP_DATA;
}

static size_t cluster_chunk(const cq_disk *disk, uint64_t offset, size_t len)
{
    const uint64_t cluster_size = UINT64_C(1) << disk->cluster_bits;
    const uint64_t remaining = cluster_size - (offset & (cluster_size - 1));

    return remaining < len ? (size_t)remaining : len;
}

static void zero_bytes(unsigned char *out, size_t len)
{
    for (size_t index = 0; index < len; ++index) {
        out[index] = 0;
    }
}

static int valid_chain(const cq_disk *disk)
{
    for (unsigned int depth = 0; disk != NULL; ++depth, disk = disk->parent) {
        if (depth == CQ_MAX_CHAIN_DEPTH || disk->fetch == NULL ||
            ((disk->parent == NULL) != (disk->backing_name[0] == '\0'))) {
            return 0;
        }
    }
    return 1;
}

int cq_read(const cq_disk *disk, uint64_t offset, void *out, size_t len)
{
    unsigned char *bytes = out;

    if (disk == NULL || (out == NULL && len != 0) || !valid_chain(disk) ||
        !in_range(offset, len, disk->virtual_size)) {
        return -1;
    }
    while (len != 0) {
        const cq_disk *layer = disk;
        size_t chunk = len;
        uint64_t host;
        enum mapping_kind kind = MAP_ZERO;

        for (; layer != NULL && offset < layer->virtual_size; layer = layer->parent) {
            uint64_t available = layer->virtual_size - offset;

            chunk = cluster_chunk(layer, offset, chunk);
            if (available < chunk) {
                chunk = (size_t)available;
            }
            kind = map_cluster(layer, offset, &host);
            if (kind != MAP_HOLE) {
                break;
            }
        }
        if (kind == MAP_INVALID) {
            return -1;
        }
        if (kind == MAP_DATA) {
            if (layer->fetch(layer->ctx, host, bytes, chunk) != 0) {
                return -1;
            }
        } else {
            zero_bytes(bytes, chunk);
        }
        offset += chunk;
        bytes += chunk;
        len -= chunk;
    }
    return 0;
}
