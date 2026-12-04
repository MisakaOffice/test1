#include "qcow2rw.h"

#define CLUSTER ((uint64_t)CQ_RW_CLUSTER_SIZE)
#define CLUSTER_BITS 16u
#define L2_ENTRIES (CLUSTER / 8)
#define L1_SPAN (CLUSTER * L2_ENTRIES)
#define REF_ENTRIES (CLUSTER / 2)
#define REF_TABLE_LIMIT (UINT64_C(8) * 1024 * 1024)
#define OFFSET_MASK UINT64_C(0x00fffffffffffe00)
#define COPIED (UINT64_C(1) << 63)
#define ZERO UINT64_C(1)
#define HOST_LIMIT (UINT64_C(1) << 56)
#define DIRTY_BYTE 79u
#define QCOW_BACKING_FORMAT UINT64_C(0xe2792aca)
#define QCOW_FEATURE_TABLE UINT64_C(0x6803f857)

struct open_reader {
    cq_read_at fetch;
    void *ctx;
    uint64_t size;
    int failed;
};

struct allocation {
    uint64_t host;
    uint64_t block;
    uint64_t new_block;
    uint64_t table_entry;
    uint64_t end;
};

struct allocation_scan {
    uint64_t cached_block;
};

static uint64_t load_be(const unsigned char *bytes, size_t len)
{
    uint64_t value = 0;

    for (size_t index = 0; index < len; ++index) {
        value = (value << 8) | bytes[index];
    }
    return value;
}

static void store_be(unsigned char *bytes, size_t len, uint64_t value)
{
    while (len != 0) {
        bytes[--len] = (unsigned char)value;
        value >>= 8;
    }
}

static void clear_bytes(unsigned char *bytes, size_t len)
{
    for (size_t index = 0; index < len; ++index) {
        bytes[index] = 0;
    }
}

static void copy_bytes(void *destination, const void *source, size_t len)
{
    unsigned char *out = destination;
    const unsigned char *in = source;

    for (size_t index = 0; index < len; ++index) {
        out[index] = in[index];
    }
}

static int in_range(uint64_t offset, uint64_t len, uint64_t limit)
{
    return offset <= limit && len <= limit - offset;
}

static uint64_t cluster_count(uint64_t bytes)
{
    return bytes / CLUSTER + (bytes % CLUSTER != 0);
}

static uint64_t ref_block_offset(uint64_t cluster)
{
    return (cluster % REF_ENTRIES) * 2;
}

static int read_bytes(const cq_disk *disk, uint64_t offset, void *out, size_t len)
{
    if (!in_range(offset, len, disk->file_size)) {
        return CQ_RW_INVALID;
    }
    return disk->fetch(disk->ctx, offset, out, len) == 0 ? CQ_RW_OK : CQ_RW_IO;
}

static int read_value(const cq_disk *disk, uint64_t offset, size_t len, uint64_t *value)
{
    unsigned char bytes[8];
    int result = read_bytes(disk, offset, bytes, len);

    if (result == CQ_RW_OK) {
        *value = load_be(bytes, len);
    }
    return result;
}

static int write_bytes(cq_rw *writer, uint64_t offset, const void *bytes, size_t len)
{
    if (!in_range(offset, len, writer->leaf.file_size)) {
        return CQ_RW_INVALID;
    }
    return writer->io.write_at(writer->leaf.ctx, offset, bytes, len) == 0 ? CQ_RW_OK : CQ_RW_IO;
}

static int write_value(cq_rw *writer, uint64_t offset, size_t len, uint64_t value)
{
    unsigned char bytes[8];

    store_be(bytes, len, value);
    return write_bytes(writer, offset, bytes, len);
}

static int sync_file(cq_rw *writer)
{
    return writer->io.flush(writer->leaf.ctx) == 0 ? CQ_RW_OK : CQ_RW_IO;
}

size_t cq_rw_workspace_size(uint64_t leaf_file_size)
{
    uint64_t bitmap_bytes;

    if (leaf_file_size < CLUSTER || leaf_file_size > HOST_LIMIT) {
        return 0;
    }
    bitmap_bytes = (cluster_count(leaf_file_size) + 7) / 8;
    if (bitmap_bytes > SIZE_MAX - CQ_RW_CLUSTER_SIZE) {
        return 0;
    }
    return CQ_RW_CLUSTER_SIZE + (size_t)bitmap_bytes;
}

static int fetch_for_open(void *context, uint64_t offset, void *out, size_t len)
{
    struct open_reader *reader = context;

    if (!in_range(offset, len, reader->size)) {
        return -1;
    }
    if (reader->fetch(reader->ctx, offset, out, len) != 0) {
        reader->failed = 1;
        return -1;
    }
    return 0;
}

static int open_disk(cq_disk *out, const cq_disk *in)
{
    struct open_reader reader;

    if (in->fetch == NULL || in->file_size < CLUSTER || in->file_size > HOST_LIMIT) {
        return CQ_RW_INVALID;
    }
    reader.fetch = in->fetch;
    reader.ctx = in->ctx;
    reader.size = in->file_size;
    reader.failed = 0;
    if (cq_open(out, fetch_for_open, &reader, reader.size) != 0) {
        return reader.failed ? CQ_RW_IO : CQ_RW_INVALID;
    }
    out->ctx = reader.ctx;
    out->fetch = reader.fetch;
    return CQ_RW_OK;
}

static int validate_header(cq_rw *writer)
{
    const cq_disk *disk = &writer->leaf;
    const unsigned char *header = writer->work;
    uint64_t cursor, end, virtual_clusters;
    int result;

    if (disk->version != 3 || disk->cluster_bits != CLUSTER_BITS || disk->refcount_order != 4 ||
        (disk->virtual_size & (CQ_RW_SECTOR_SIZE - 1)) != 0) {
        return CQ_RW_INVALID;
    }
    result = read_bytes(disk, 0, writer->work, CQ_RW_CLUSTER_SIZE);
    if (result != CQ_RW_OK) {
        return result;
    }
    end = load_be(header + 8, 8);
    virtual_clusters = cluster_count(disk->virtual_size);
    if (end == 0 || disk->refcount_bytes > REF_TABLE_LIMIT ||
        disk->l1_bytes / 8 != (virtual_clusters + L2_ENTRIES - 1) / L2_ENTRIES ||
        (disk->file_size & (CQ_RW_SECTOR_SIZE - 1)) != 0) {
        return CQ_RW_INVALID;
    }
    cursor = load_be(header + 100, 4);
    if ((cursor != 104 && cursor != 112) || load_be(header + 72, 8) != 0 ||
        load_be(header + 80, 8) != 0 || load_be(header + 88, 8) != 0 ||
        (cursor == 112 && load_be(header + 104, 8) != 0)) {
        return CQ_RW_INVALID;
    }
    while (in_range(cursor, 8, end)) {
        uint64_t type = load_be(header + cursor, 4);
        uint64_t len = load_be(header + cursor + 4, 4);

        if (type == 0) {
            return len == 0 ? CQ_RW_OK : CQ_RW_INVALID;
        }
        cursor += 8;
        if ((type != QCOW_BACKING_FORMAT && type != QCOW_FEATURE_TABLE) ||
            !in_range(cursor, (len + 7) & ~UINT64_C(7), end)) {
            return CQ_RW_INVALID;
        }
        cursor += (len + 7) & ~UINT64_C(7);
    }
    return CQ_RW_INVALID;
}

static int valid_host(const cq_disk *disk, uint64_t host)
{
    return host != 0 && (host & ~(OFFSET_MASK & ~(CLUSTER - 1))) == 0 &&
           in_range(host, CLUSTER, disk->file_size);
}

static int mark_clusters(cq_rw *writer, uint64_t offset, uint64_t bytes)
{
    unsigned char *bitmap = writer->work + CQ_RW_CLUSTER_SIZE;
    uint64_t index = offset / CLUSTER;
    uint64_t end = index + cluster_count(bytes);

    for (; index < end; ++index) {
        unsigned char bit = (unsigned char)(1u << (index % 8));

        if ((bitmap[index / 8] & bit) != 0) {
            return CQ_RW_INVALID;
        }
        bitmap[index / 8] |= bit;
    }
    return CQ_RW_OK;
}

static int ref_table_entry(const cq_disk *disk, uint64_t cluster, uint64_t *entry)
{
    uint64_t index = cluster / REF_ENTRIES;

    if (index >= disk->refcount_bytes / 8) {
        return CQ_RW_NO_SPACE;
    }
    *entry = disk->refcount_offset + index * 8;
    return CQ_RW_OK;
}

static uint64_t ref_entry(uint64_t block, uint64_t cluster)
{
    return block + ref_block_offset(cluster);
}

static int validate_refblocks(cq_rw *writer)
{
    const cq_disk *disk = &writer->leaf;
    uint64_t table_clusters = disk->refcount_bytes / CLUSTER;

    for (uint64_t table = 0; table < table_clusters; ++table) {
        int result = read_bytes(disk, disk->refcount_offset + table * CLUSTER,
                                writer->work, CQ_RW_CLUSTER_SIZE);

        if (result != CQ_RW_OK) {
            return result;
        }
        for (uint64_t index = 0; index < L2_ENTRIES; ++index) {
            uint64_t block = load_be(writer->work + index * 8, 8);

            if (block != 0 && (!valid_host(disk, block) ||
                               mark_clusters(writer, block, CLUSTER) != CQ_RW_OK)) {
                return CQ_RW_INVALID;
            }
        }
    }
    return CQ_RW_OK;
}

static int validate_l2(cq_rw *writer, uint64_t l2, uint64_t used)
{
    const cq_disk *disk = &writer->leaf;
    int result = read_bytes(disk, l2, writer->work, CQ_RW_CLUSTER_SIZE);

    if (result != CQ_RW_OK) {
        return result;
    }
    for (uint64_t index = 0; index < L2_ENTRIES; ++index) {
        uint64_t entry = load_be(writer->work + index * 8, 8);
        uint64_t host = entry & OFFSET_MASK;

        if (entry == 0) {
            continue;
        }
        if (index >= used) {
            return CQ_RW_INVALID;
        }
        if (entry == ZERO) {
            continue;
        }
        if ((entry & COPIED) == 0 || (entry & ~(COPIED | OFFSET_MASK | ZERO)) != 0 ||
            !valid_host(disk, host) || mark_clusters(writer, host, CLUSTER) != CQ_RW_OK) {
            return CQ_RW_INVALID;
        }
    }
    return CQ_RW_OK;
}

static int validate_mappings(cq_rw *writer)
{
    const cq_disk *disk = &writer->leaf;
    uint64_t guest_clusters = cluster_count(disk->virtual_size);

    for (uint64_t index = 0; index < disk->l1_bytes / 8; ++index) {
        uint64_t entry, l2;
        int result = read_value(disk, disk->l1_offset + index * 8, 8, &entry);

        if (result != CQ_RW_OK) {
            return result;
        }
        if (entry == 0) {
            continue;
        }
        l2 = entry & OFFSET_MASK;
        if ((entry & COPIED) == 0 || (entry & ~(COPIED | OFFSET_MASK)) != 0 || !valid_host(disk, l2) ||
            mark_clusters(writer, l2, CLUSTER) != CQ_RW_OK) {
            return CQ_RW_INVALID;
        }
        result = validate_l2(writer, l2, guest_clusters - index * L2_ENTRIES);
        if (result != CQ_RW_OK) {
            return result;
        }
    }
    return CQ_RW_OK;
}

static int validate_counts(cq_rw *writer)
{
    const cq_disk *disk = &writer->leaf;
    const unsigned char *bitmap = writer->work + CQ_RW_CLUSTER_SIZE;
    uint64_t clusters = cluster_count(disk->file_size);
    uint64_t table_entries = disk->refcount_bytes / 8;

    if ((clusters - 1) / REF_ENTRIES >= table_entries) {
        return CQ_RW_INVALID;
    }
    for (uint64_t table = 0; table < table_entries;) {
        unsigned char table_bytes[512];
        size_t batch = sizeof(table_bytes) / 8;
        int result;

        if (table_entries - table < batch) {
            batch = (size_t)(table_entries - table);
        }
        result = read_bytes(disk, disk->refcount_offset + table * 8, table_bytes, batch * 8);
        if (result != CQ_RW_OK) {
            return result;
        }
        for (size_t entry = 0; entry < batch; ++entry, ++table) {
            uint64_t block = load_be(table_bytes + entry * 8, 8);
            uint64_t base = table * REF_ENTRIES;
            uint64_t count = REF_ENTRIES;

            if (block != 0) {
                result = read_bytes(disk, block, writer->work, CQ_RW_CLUSTER_SIZE);
                if (result != CQ_RW_OK) {
                    return result;
                }
            } else if (base >= clusters) {
                continue;
            } else if (clusters - base < count) {
                count = clusters - base;
            }
            for (uint64_t index = 0; index < count; ++index) {
                uint64_t cluster = base + index;
                unsigned int expected = cluster < clusters ? (bitmap[cluster / 8] >> (cluster % 8)) & 1u : 0;
                uint64_t actual = block == 0 ? 0 : load_be(writer->work + index * 2, 2);

                if (actual != expected) {
                    return CQ_RW_INVALID;
                }
                if (actual == 0 && cluster < writer->next_free) {
                    writer->next_free = cluster;
                }
            }
        }
    }
    return CQ_RW_OK;
}

static int validate_layout(cq_rw *writer, size_t required)
{
    const cq_disk *disk = &writer->leaf;
    int result;

    clear_bytes(writer->work + CQ_RW_CLUSTER_SIZE, required - CQ_RW_CLUSTER_SIZE);
    if (mark_clusters(writer, 0, CLUSTER) != CQ_RW_OK ||
        mark_clusters(writer, disk->l1_offset, disk->l1_bytes) != CQ_RW_OK ||
        mark_clusters(writer, disk->refcount_offset, disk->refcount_bytes) != CQ_RW_OK) {
        return CQ_RW_INVALID;
    }
    writer->next_free = cluster_count(disk->file_size);
    result = validate_refblocks(writer);
    if (result == CQ_RW_OK) {
        result = validate_mappings(writer);
    }
    return result == CQ_RW_OK ? validate_counts(writer) : result;
}

int cq_rw_open(cq_rw *writer, const cq_disk *leaf, const cq_rw_io *io,
               void *workspace, size_t workspace_size)
{
    const cq_disk *middle, *base;
    size_t required;
    int result;

    if (writer == NULL) {
        return CQ_RW_INVALID;
    }
    writer->ready = 0;
    if (leaf == NULL || io == NULL || io->write_at == NULL || io->extend == NULL ||
        io->flush == NULL || io->max_file_size > HOST_LIMIT || leaf->file_size > io->max_file_size ||
        workspace == NULL) {
        return CQ_RW_INVALID;
    }
    middle = leaf->parent;
    base = middle == NULL ? NULL : middle->parent;
    if (base == NULL || base->parent != NULL ||
        (leaf->ctx == middle->ctx && leaf->fetch == middle->fetch) ||
        (leaf->ctx == base->ctx && leaf->fetch == base->fetch) ||
        (middle->ctx == base->ctx && middle->fetch == base->fetch)) {
        return CQ_RW_INVALID;
    }
    required = cq_rw_workspace_size(leaf->file_size);
    if (required == 0 || workspace_size < required) {
        return CQ_RW_INVALID;
    }
    result = open_disk(&writer->leaf, leaf);
    if (result == CQ_RW_OK) {
        result = open_disk(&writer->ancestors[0], middle);
    }
    if (result == CQ_RW_OK) {
        result = open_disk(&writer->ancestors[1], base);
    }
    if (result != CQ_RW_OK) {
        return result;
    }
    if (writer->leaf.backing_name[0] == '\0' || writer->ancestors[0].backing_name[0] == '\0' ||
        writer->ancestors[1].backing_name[0] != '\0' ||
        writer->leaf.virtual_size != writer->ancestors[0].virtual_size ||
        writer->leaf.virtual_size != writer->ancestors[1].virtual_size) {
        return CQ_RW_INVALID;
    }
    writer->leaf.parent = &writer->ancestors[0];
    writer->ancestors[0].parent = &writer->ancestors[1];
    writer->io.write_at = io->write_at;
    writer->io.extend = io->extend;
    writer->io.flush = io->flush;
    writer->io.max_file_size = io->max_file_size;
    writer->work = workspace;
    result = validate_header(writer);
    if (result == CQ_RW_OK) {
        result = validate_layout(writer, required);
    }
    writer->ready = result == CQ_RW_OK;
    return result;
}

int cq_rw_read(const cq_rw *writer, uint64_t offset, void *out, size_t len)
{
    if (writer == NULL || !writer->ready) {
        return CQ_RW_STOPPED;
    }
    if ((out == NULL && len != 0) || !in_range(offset, len, writer->leaf.virtual_size)) {
        return CQ_RW_INVALID;
    }
    return cq_read(&writer->leaf, offset, out, len) == 0 ? CQ_RW_OK : CQ_RW_IO;
}

static int find_allocation(const cq_rw *writer, uint64_t cursor, uint64_t end, uint64_t planned_block,
                           struct allocation_scan *scan, struct allocation *allocation)
{
    const cq_disk *disk = &writer->leaf;
    uint64_t physical_clusters = cluster_count(disk->file_size);

    for (;;) {
        uint64_t host = cursor * CLUSTER;
        uint64_t limit = cursor + REF_ENTRIES - cursor % REF_ENTRIES;
        uint64_t block, table;
        int result;

        if (host >= HOST_LIMIT) {
            return CQ_RW_NO_SPACE;
        }
        result = ref_table_entry(disk, cursor, &table);
        if (result != CQ_RW_OK) {
            return result;
        }
        result = read_value(disk, table, 8, &block);
        if (result != CQ_RW_OK) {
            return result;
        }
        allocation->new_block = 0;
        if (planned_block != 0 && cursor / REF_ENTRIES == (planned_block / CLUSTER) / REF_ENTRIES) {
            block = planned_block;
        } else if (block != 0) {
            if (!valid_host(disk, block)) {
                return CQ_RW_INVALID;
            }
            if (cursor < physical_clusters) {
                uint64_t stop = physical_clusters < limit ? physical_clusters : limit;

                if (scan->cached_block != block) {
                    result = read_bytes(disk, block, writer->work, CQ_RW_CLUSTER_SIZE);
                    if (result != CQ_RW_OK) {
                        return result;
                    }
                    scan->cached_block = block;
                }
                while (cursor < stop && load_be(writer->work + ref_block_offset(cursor), 2) != 0) {
                    ++cursor;
                }
                if (cursor == limit) {
                    continue;
                }
                host = cursor * CLUSTER;
            }
        } else if (host < end || cursor + 1 == limit) {
            cursor = limit;
            continue;
        } else {
            block = host;
            allocation->new_block = block;
            host += CLUSTER;
        }
        if (host >= HOST_LIMIT || host + CLUSTER > writer->io.max_file_size) {
            return CQ_RW_NO_SPACE;
        }
        allocation->host = host;
        allocation->block = block;
        allocation->table_entry = table;
        allocation->end = host + CLUSTER > end ? host + CLUSTER : end;
        return CQ_RW_OK;
    }
}

static int reserve_cluster(cq_rw *writer, uint64_t *host)
{
    struct allocation allocation;
    struct allocation_scan scan = {0};
    int result = find_allocation(writer, writer->next_free, writer->leaf.file_size, 0,
                                 &scan, &allocation);

    if (result != CQ_RW_OK) {
        return result;
    }
    if (allocation.end > writer->leaf.file_size) {
        if (writer->io.extend(writer->leaf.ctx, allocation.end) != 0) {
            return CQ_RW_IO;
        }
        writer->leaf.file_size = allocation.end;
    }
    if (allocation.new_block != 0) {
        clear_bytes(writer->work, CQ_RW_CLUSTER_SIZE);
        store_be(writer->work + ref_block_offset(allocation.new_block / CLUSTER), 2, 1);
        store_be(writer->work + ref_block_offset(allocation.host / CLUSTER), 2, 1);
        result = write_bytes(writer, allocation.new_block, writer->work, CQ_RW_CLUSTER_SIZE);
        if (result == CQ_RW_OK) {
            result = sync_file(writer);
        }
        if (result == CQ_RW_OK) {
            result = write_value(writer, allocation.table_entry, 8, allocation.new_block);
        }
    } else {
        result = write_value(writer, ref_entry(allocation.block, allocation.host / CLUSTER), 2, 1);
    }
    if (result == CQ_RW_OK) {
        writer->next_free = allocation.host / CLUSTER + 1;
        *host = allocation.host;
    }
    return result;
}

static int release_cluster(cq_rw *writer, uint64_t host)
{
    uint64_t cluster = host / CLUSTER;
    uint64_t table, block, count;
    int result = ref_table_entry(&writer->leaf, cluster, &table);

    if (result == CQ_RW_OK) {
        result = read_value(&writer->leaf, table, 8, &block);
    }
    if (result != CQ_RW_OK) {
        return result;
    }
    if (!valid_host(&writer->leaf, block)) {
        return CQ_RW_INVALID;
    }
    result = read_value(&writer->leaf, ref_entry(block, cluster), 2, &count);
    if (result != CQ_RW_OK || count != 1) {
        return result == CQ_RW_OK ? CQ_RW_INVALID : result;
    }
    result = write_value(writer, ref_entry(block, cluster), 2, 0);
    if (result == CQ_RW_OK && cluster < writer->next_free) {
        writer->next_free = cluster;
    }
    return result;
}

static int lookup_mapping(const cq_rw *writer, uint64_t guest, uint64_t *l1_slot,
                          uint64_t *l2, uint64_t *entry)
{
    uint64_t value;
    int result;

    *l1_slot = writer->leaf.l1_offset + (guest / L1_SPAN) * 8;
    result = read_value(&writer->leaf, *l1_slot, 8, &value);
    if (result != CQ_RW_OK) {
        return result;
    }
    *l2 = value & OFFSET_MASK;
    *entry = 0;
    return *l2 == 0 ? CQ_RW_OK :
           read_value(&writer->leaf, *l2 + ((guest / CLUSTER) % L2_ENTRIES) * 8, 8, entry);
}

static size_t guest_cluster_bytes(const cq_disk *disk, uint64_t start)
{
    uint64_t available = disk->virtual_size - start;

    return (size_t)(available < CLUSTER ? available : CLUSTER);
}

static size_t write_chunk(uint64_t offset, size_t len)
{
    size_t left = CQ_RW_CLUSTER_SIZE - (size_t)(offset % CLUSTER);

    return len < left ? len : left;
}

static int preflight_write(cq_rw *writer, uint64_t offset, size_t len)
{
    struct allocation_scan scan = {0};
    uint64_t cursor = writer->next_free;
    uint64_t end = writer->leaf.file_size;
    uint64_t planned_block = 0;
    uint64_t checked_l1 = UINT64_MAX;

    while (len != 0) {
        size_t chunk = write_chunk(offset, len);
        uint64_t start = offset - offset % CLUSTER;
        size_t bytes = guest_cluster_bytes(&writer->leaf, start);
        uint64_t l1_slot, l2, entry;
        struct allocation allocation;
        int result = lookup_mapping(writer, start, &l1_slot, &l2, &entry);

        if (result != CQ_RW_OK) {
            return result;
        }
        for (unsigned int needed = l2 == 0 && l1_slot != checked_l1 ? 2u : 1u; needed != 0; --needed) {
            result = find_allocation(writer, cursor, end, planned_block, &scan, &allocation);
            if (result != CQ_RW_OK) {
                return result;
            }
            cursor = allocation.host / CLUSTER + 1;
            end = allocation.end;
            if (allocation.new_block != 0) {
                planned_block = allocation.new_block;
            }
        }
        if (chunk != bytes) {
            scan.cached_block = 0;
            if (cq_read(&writer->leaf, start, writer->work, bytes) != 0) {
                return CQ_RW_IO;
            }
        }
        checked_l1 = l1_slot;
        offset += chunk;
        len -= chunk;
    }
    return CQ_RW_OK;
}

static int write_cluster(cq_rw *writer, uint64_t offset, const unsigned char *data, size_t len)
{
    uint64_t start = offset - offset % CLUSTER;
    uint64_t l1_slot, l2, entry, host;
    size_t bytes = guest_cluster_bytes(&writer->leaf, start);
    int result = lookup_mapping(writer, start, &l1_slot, &l2, &entry);
    int new_l2;

    if (result != CQ_RW_OK) {
        return result;
    }
    new_l2 = l2 == 0;
    if (new_l2) {
        result = reserve_cluster(writer, &l2);
        if (result != CQ_RW_OK) {
            return result;
        }
    }
    result = reserve_cluster(writer, &host);
    if (result != CQ_RW_OK) {
        return result;
    }
    if (len != bytes && cq_read(&writer->leaf, start, writer->work, bytes) != 0) {
        return CQ_RW_IO;
    }
    clear_bytes(writer->work + bytes, CQ_RW_CLUSTER_SIZE - bytes);
    copy_bytes(writer->work + (size_t)(offset - start), data, len);
    result = write_bytes(writer, host, writer->work, CQ_RW_CLUSTER_SIZE);
    if (result == CQ_RW_OK && new_l2) {
        clear_bytes(writer->work, CQ_RW_CLUSTER_SIZE);
        store_be(writer->work + ((start / CLUSTER) % L2_ENTRIES) * 8, 8, host | COPIED);
        result = write_bytes(writer, l2, writer->work, CQ_RW_CLUSTER_SIZE);
    }
    if (result == CQ_RW_OK) {
        result = sync_file(writer);
    }
    if (result != CQ_RW_OK) {
        return result;
    }
    if (new_l2) {
        result = write_value(writer, l1_slot, 8, l2 | COPIED);
    } else {
        result = write_value(writer, l2 + ((start / CLUSTER) % L2_ENTRIES) * 8, 8, host | COPIED);
    }
    if (result == CQ_RW_OK) {
        result = sync_file(writer);
    }
    if (result == CQ_RW_OK && (entry & OFFSET_MASK) != 0) {
        result = release_cluster(writer, entry & OFFSET_MASK);
    }
    return result;
}

int cq_rw_write(cq_rw *writer, uint64_t offset, const void *data, size_t len)
{
    const unsigned char *bytes = data;
    int result;

    if (writer == NULL || !writer->ready) {
        return CQ_RW_STOPPED;
    }
    if ((data == NULL && len != 0) || (offset & (CQ_RW_SECTOR_SIZE - 1)) != 0 ||
        (len & (CQ_RW_SECTOR_SIZE - 1)) != 0 || !in_range(offset, len, writer->leaf.virtual_size)) {
        return CQ_RW_INVALID;
    }
    if (len == 0) {
        return CQ_RW_OK;
    }
    result = preflight_write(writer, offset, len);
    if (result != CQ_RW_OK) {
        if (result != CQ_RW_NO_SPACE) {
            writer->ready = 0;
        }
        return result;
    }

    result = write_value(writer, DIRTY_BYTE, 1, 1);
    if (result == CQ_RW_OK) {
        result = sync_file(writer);
    }
    while (result == CQ_RW_OK && len != 0) {
        size_t chunk = write_chunk(offset, len);

        result = write_cluster(writer, offset, bytes, chunk);
        offset += chunk;
        bytes += chunk;
        len -= chunk;
    }
    if (result == CQ_RW_OK) {
        result = sync_file(writer);
    }
    if (result == CQ_RW_OK) {
        result = write_value(writer, DIRTY_BYTE, 1, 0);
    }
    if (result == CQ_RW_OK) {
        result = sync_file(writer);
    }
    if (result != CQ_RW_OK) {
        writer->ready = 0;
    }
    return result;
}

int cq_rw_flush(cq_rw *writer)
{
    int result;

    if (writer == NULL || !writer->ready) {
        return CQ_RW_STOPPED;
    }
    result = sync_file(writer);
    if (result != CQ_RW_OK) {
        writer->ready = 0;
    }
    return result;
}
