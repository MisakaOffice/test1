#include "ntfs_source.h"

enum {
    NTFS_FIXUP_STRIDE = 512,
    NTFS_ROOT_RECORD = 5,
    NTFS_VOLUME_RECORD = 3,
    NTFS_UPCASE_RECORD = 10,
    NTFS_UPCASE_SIZE = 65536 * 2,
    NTFS_FILE_HEADER = 48,
    NTFS_INDEX_HEADER = 24,
    NTFS_NAME_HEADER = 66,
    NTFS_FILE_IN_USE = 1,
    NTFS_FILE_DIRECTORY = 2,
    NTFS_INDEX_CHILD = 1,
    NTFS_INDEX_END = 2,
    NTFS_DOS_NAME = 2,
    NTFS_ATTR_STANDARD = 0x10,
    NTFS_ATTR_LIST = 0x20,
    NTFS_ATTR_NAME = 0x30,
    NTFS_ATTR_VOLUME_INFO = 0x70,
    NTFS_ATTR_DATA = 0x80,
    NTFS_ATTR_INDEX_ROOT = 0x90,
    NTFS_ATTR_INDEX_ALLOC = 0xa0,
    NTFS_ATTR_BITMAP = 0xb0,
    NTFS_ATTR_REPARSE = 0xc0,
    NTFS_SPECIAL_FILE = 0x40 | 0x200 | 0x400 | 0x800 | 0x1000 | 0x4000 | 0x40000 | 0x400000
};

#define NTFS_RECORD_NUMBER UINT64_C(0x0000ffffffffffff)

typedef struct {
    const uint8_t *header;
    const uint8_t *value;
    size_t length;
} ntfs_attribute;

typedef struct {
    ntfs_attribute standard;
    ntfs_attribute data;
    ntfs_attribute info;
    ntfs_attribute root;
    ntfs_attribute allocation;
    ntfs_attribute bitmap;
} ntfs_attributes;

typedef struct {
    uint64_t reference;
    uint8_t spelling[2 * LAYER_NAME_MAX];
    uint8_t name_space;
} ntfs_match;

typedef struct {
    uint64_t directory;
    size_t blocks;
    size_t queued;
    size_t vcn_unit;
    const char *name;
    size_t name_length;
    ntfs_match match;
} ntfs_lookup;

static uint64_t little(const uint8_t *bytes, size_t width)
{
    uint64_t value = 0;
    while (width != 0) {
        value = (value << 8) | bytes[--width];
    }
    return value;
}

static bool power_of_two(uint32_t value)
{
    return value != 0 && (value & (value - 1)) == 0;
}

static uint32_t record_size(uint8_t code, uint32_t cluster_size)
{
    if (code >= 0x80) {
        unsigned shift = 256u - code;
        return shift <= 12 ? 1u << shift : 0;
    }
    return code * cluster_size;
}

static ntfs_status read_range(const ntfs_volume *volume, uint64_t offset, void *out, size_t length)
{
    if (offset > volume->disk_size || length > volume->disk_size - offset) {
        return NTFS_INVALID;
    }
    return volume->read(volume->context, offset, out, length) == 0 ? NTFS_OK : NTFS_IO_ERROR;
}

static ntfs_status stream_read(const ntfs_volume *volume, const ntfs_stream *stream,
                               uint64_t offset, void *out, size_t length)
{
    if (offset > stream->initialized || length > stream->initialized - offset || (length != 0 && out == NULL)) {
        return NTFS_INVALID;
    }
    uint8_t *next = out;
    size_t first = 0;
    size_t end = stream->count;
    while (first < end) {
        size_t middle = first + (end - first) / 2;
        const ntfs_run *run = stream->runs + middle;
        if (offset >= run->offset + run->length) {
            first = middle + 1;
        } else {
            end = middle;
        }
    }
    while (length != 0 && first < stream->count) {
        const ntfs_run *run = stream->runs + first;
        if (offset < run->offset || offset >= run->offset + run->length) {
            return NTFS_INVALID;
        }
        uint64_t within = offset - run->offset;
        uint64_t available = run->length - within;
        size_t request = available < length ? (size_t)available : length;
        if (request > (1u << 20)) {
            request = 1u << 20;
        }
        ntfs_status status = read_range(volume, run->disk_offset + within, next, request);
        if (status != NTFS_OK) {
            return status;
        }
        offset += request;
        next += request;
        length -= request;
        first += request == available;
    }
    return length == 0 ? NTFS_OK : NTFS_INVALID;
}

int ntfs_read_file(const ntfs_volume *volume, const ntfs_stream *stream, uint64_t offset, void *out, size_t length)
{
    return stream_read(volume, stream, offset, out, length) == NTFS_OK ? 0 : -1;
}

static ntfs_status decode_stream(const ntfs_volume *volume, const ntfs_attribute *attribute, ntfs_stream *stream)
{
    const uint8_t *header = attribute->header;
    if (header == NULL) {
        return NTFS_INVALID;
    }
    if (!header[8] || little(header + 34, 2) != 0 || little(header + 16, 8) != 0) {
        return NTFS_UNSUPPORTED;
    }
    uint64_t allocated = little(header + 40, 8);
    uint64_t clusters = volume->disk_size / volume->cluster_size;
    uint64_t virtual_limit = allocated / volume->cluster_size;
    stream->count = 0;
    stream->size = little(header + 48, 8);
    stream->initialized = little(header + 56, 8);
    if (virtual_limit == 0 || virtual_limit > clusters || allocated % volume->cluster_size != 0 ||
        little(header + 24, 8) != virtual_limit - 1 || stream->size > allocated ||
        stream->initialized > stream->size) {
        return NTFS_INVALID;
    }

    const uint8_t *cursor = attribute->value;
    size_t remaining = attribute->length;
    uint64_t logical = 0;
    uint64_t physical = 0;
    while (remaining != 0) {
        uint8_t code = *cursor++;
        --remaining;
        if (code == 0) {
            return logical == virtual_limit ? NTFS_OK : NTFS_INVALID;
        }
        size_t length_bytes = code & 15u;
        size_t offset_bytes = code >> 4;
        if (length_bytes == 0 || length_bytes > 8 || offset_bytes > 8 || length_bytes + offset_bytes > remaining) {
            return NTFS_INVALID;
        }
        if (offset_bytes == 0) {
            return NTFS_UNSUPPORTED;
        }
        uint64_t clusters_in_run = little(cursor, length_bytes);
        uint64_t delta = little(cursor + length_bytes, offset_bytes);
        if (clusters_in_run == 0 || clusters_in_run > virtual_limit - logical) {
            return NTFS_INVALID;
        }
        cursor += length_bytes + offset_bytes;
        remaining -= length_bytes + offset_bytes;
        if ((cursor[-1] & 0x80) != 0) {
            uint64_t magnitude = (~delta & (UINT64_MAX >> (64 - 8 * offset_bytes))) + 1;
            if (magnitude > physical) {
                return NTFS_INVALID;
            }
            physical -= magnitude;
        } else {
            if (delta > clusters - physical) {
                return NTFS_INVALID;
            }
            physical += delta;
        }
        if (physical == 0 || clusters_in_run > clusters - physical) {
            return NTFS_INVALID;
        }
        if (stream->count == NTFS_MAX_RUNS) {
            return NTFS_LIMIT;
        }
        ntfs_run run = {logical * volume->cluster_size, physical * volume->cluster_size,
                        clusters_in_run * volume->cluster_size};
        for (size_t index = 0; index < stream->count; ++index) {
            const ntfs_run *prior = stream->runs + index;
            if (run.disk_offset < prior->disk_offset + prior->length &&
                prior->disk_offset < run.disk_offset + run.length) {
                return NTFS_INVALID;
            }
        }
        stream->runs[stream->count++] = run;
        logical += clusters_in_run;
    }
    return NTFS_INVALID;
}

static bool fix_record(uint8_t *record, size_t size, const char *magic, size_t header, size_t first)
{
    size_t update = (size_t)little(record + 4, 2);
    size_t count = (size_t)little(record + 6, 2);
    if (!layer_equal(record, magic, 4) || count != 1 + size / NTFS_FIXUP_STRIDE ||
        update < header || (update & 1) != 0 || update + count * 2 > NTFS_FIXUP_STRIDE - 2 ||
        update + count * 2 > first) {
        return false;
    }
    const uint8_t *sequence = record + update;
    for (size_t index = 1; index < count; ++index) {
        uint8_t *trailer = record + index * NTFS_FIXUP_STRIDE - 2;
        if (!layer_equal(trailer, sequence, 2)) {
            return false;
        }
        trailer[0] = sequence[2 * index];
        trailer[1] = sequence[2 * index + 1];
    }
    return true;
}

static ntfs_status parse_file(ntfs_volume *volume, uint64_t number, bool directory)
{
    uint8_t *record = volume->record;
    size_t first = (size_t)little(record + 20, 2);
    size_t used = (size_t)little(record + 24, 4);
    uint64_t flags = little(record + 22, 2);
    if (used > volume->record_size || first > used || used - first < 4 || (first & 7) != 0 ||
        little(record + 28, 4) != volume->record_size || (uint32_t)little(record + 44, 4) != (uint32_t)number ||
        !fix_record(record, volume->record_size, "FILE", NTFS_FILE_HEADER, first) ||
        (flags & NTFS_FILE_IN_USE) == 0 || ((flags & NTFS_FILE_DIRECTORY) != 0) != directory) {
        return NTFS_INVALID;
    }
    if (little(record + 32, 8) != 0 || (flags & ~UINT64_C(3)) != 0) {
        return NTFS_UNSUPPORTED;
    }
    return NTFS_OK;
}

static ntfs_status read_record(ntfs_volume *volume, uint64_t reference, bool check_sequence, bool directory)
{
    uint64_t number = reference & NTFS_RECORD_NUMBER;
    uint64_t offset = number * volume->record_size;
    ntfs_status status = stream_read(volume, &volume->mft, offset, volume->record, volume->record_size);
    if (status != NTFS_OK) {
        return status;
    }
    status = parse_file(volume, number, directory);
    if (status == NTFS_OK && check_sequence && little(volume->record + 16, 2) != (reference >> 48)) {
        return NTFS_INVALID;
    }
    return status;
}

static bool file_name(const uint8_t *key, size_t length)
{
    return length >= NTFS_NAME_HEADER && key[64] != 0 && key[65] <= 3 &&
        length == NTFS_NAME_HEADER + (size_t)key[64] * 2;
}

static ntfs_status read_attributes(const uint8_t *record, ntfs_attributes *attrs,
                                   const ntfs_lookup *lookup, bool upcase)
{
    static const uint8_t i30[] = {'$', 0, 'I', 0, '3', 0, '0', 0};
    static const uint8_t info_name[] = {'$', 0, 'I', 0, 'n', 0, 'f', 0, 'o', 0};
    *attrs = (ntfs_attributes){0};
    size_t first = (size_t)little(record + 20, 2);
    size_t used = (size_t)little(record + 24, 4);
    bool matched = false;
    bool dos_alias = false;
    for (size_t pos = first; used - pos >= 4;) {
        const uint8_t *header = record + pos;
        uint32_t type = (uint32_t)little(header, 4);
        if (type == UINT32_MAX) {
            if (lookup == NULL) {
                return NTFS_OK;
            }
            uint64_t links = little(record + 18, 2);
            if (!matched) {
                return NTFS_INVALID;
            }
            return links == 1 || (dos_alias && links == 2) ? NTFS_OK : NTFS_UNSUPPORTED;
        }
        if (used - pos < 16) {
            return NTFS_INVALID;
        }
        size_t size = (size_t)little(header + 4, 4);
        bool nonresident = header[8] != 0;
        size_t minimum = nonresident ? 64 : 24;
        if (size > used - pos || size < minimum || (size & 7) != 0 || header[8] > 1) {
            return NTFS_INVALID;
        }
        pos += size;
        if (type == NTFS_ATTR_LIST || type == NTFS_ATTR_REPARSE) {
            return NTFS_UNSUPPORTED;
        }
        size_t name_length = 2u * header[9];
        size_t name_offset = (size_t)little(header + 10, 2);
        size_t value = (size_t)little(header + (nonresident ? 32 : 20), 2);
        if (value < minimum || value > size ||
            (name_length != 0 && (name_offset < minimum || name_offset > value || name_length > value - name_offset))) {
            return NTFS_INVALID;
        }
        size_t length = nonresident ? size - value : (size_t)little(header + 16, 4);
        if (length > size - value) {
            return NTFS_INVALID;
        }
        if (upcase && type == NTFS_ATTR_DATA && !nonresident && little(header + 12, 2) == 0 &&
            name_length == sizeof(info_name) && layer_equal(header + name_offset, info_name, sizeof(info_name))) {
            continue;
        }
        bool directory_attr = type == NTFS_ATTR_INDEX_ROOT || type == NTFS_ATTR_INDEX_ALLOC || type == NTFS_ATTR_BITMAP;
        bool index_name = name_length == sizeof(i30) && layer_equal(header + name_offset, i30, sizeof(i30));
        if (type == NTFS_ATTR_BITMAP && !index_name) {
            continue;
        }
        ntfs_attribute *target = NULL;
        switch (type) {
        case NTFS_ATTR_STANDARD: target = &attrs->standard; break;
        case NTFS_ATTR_DATA: target = &attrs->data; break;
        case NTFS_ATTR_VOLUME_INFO: target = &attrs->info; break;
        case NTFS_ATTR_INDEX_ROOT: target = &attrs->root; break;
        case NTFS_ATTR_INDEX_ALLOC: target = &attrs->allocation; break;
        case NTFS_ATTR_BITMAP: target = &attrs->bitmap; break;
        case NTFS_ATTR_NAME:
            if (name_length != 0 || nonresident || little(header + 12, 2) != 0 || !file_name(header + value, length)) {
                return NTFS_INVALID;
            }
            if (lookup != NULL) {
                const uint8_t *key = header + value;
                if (little(key, 8) != lookup->directory) {
                    return NTFS_UNSUPPORTED;
                }
                if (key[65] == NTFS_DOS_NAME && !dos_alias && lookup->match.name_space == 1) {
                    dos_alias = true;
                } else if (!matched && key[64] == lookup->name_length && key[65] == lookup->match.name_space &&
                    layer_equal(key + NTFS_NAME_HEADER, lookup->match.spelling, lookup->name_length * 2)) {
                    matched = true;
                } else {
                    return NTFS_UNSUPPORTED;
                }
            }
            break;
        default: break;
        }
        if (target != NULL) {
            if ((directory_attr ? !index_name : name_length != 0) || little(header + 12, 2) != 0) {
                return NTFS_UNSUPPORTED;
            }
            if (target->header != NULL) {
                return NTFS_INVALID;
            }
            *target = (ntfs_attribute){header, header + value, length};
        }
    }
    return NTFS_INVALID;
}

static bool resident(const ntfs_attribute *attribute, size_t size)
{
    return attribute->header != NULL && attribute->header[8] == 0 && attribute->length >= size;
}

static ntfs_status ordinary(const ntfs_attributes *attrs)
{
    if (!resident(&attrs->standard, 48)) {
        return NTFS_INVALID;
    }
    return (little(attrs->standard.value + 32, 4) & NTFS_SPECIAL_FILE) == 0 ? NTFS_OK : NTFS_UNSUPPORTED;
}

static uint16_t ascii_upcase(uint16_t character)
{
    return character >= 'a' && character <= 'z' ? (uint16_t)(character - ('a' - 'A')) : character;
}

static ntfs_status upcase_page(ntfs_volume *volume, uint64_t offset)
{
    if (offset == volume->upcase_offset) {
        return NTFS_OK;
    }
    ntfs_status status = stream_read(volume, &volume->upcase, offset, volume->upcase_page, sizeof(volume->upcase_page));
    if (status == NTFS_OK) {
        volume->upcase_offset = offset;
    }
    return status;
}

ntfs_status ntfs_mount(ntfs_volume *volume, ntfs_read_at read, void *context, uint64_t size, uint32_t sector)
{
    return ntfs_mount_verified_cache(volume, read, context, size, sector, 0);
}

ntfs_status ntfs_mount_verified_cache(ntfs_volume *volume, ntfs_read_at read, void *context, uint64_t size, uint32_t sector, uint16_t expected_flags)
{
    if (expected_flags != 0 && expected_flags != 0x0080) {
        return NTFS_UNSUPPORTED;
    }
    volume->read = read;
    volume->context = context;
    volume->disk_size = size;
    uint8_t *boot = volume->record;
    ntfs_status status = read_range(volume, 0, boot, NTFS_FIXUP_STRIDE);
    if (status != NTFS_OK) {
        return status;
    }
    if (!layer_equal(boot + 3, "NTFS    ", 8)) {
        return NTFS_UNRECOGNIZED;
    }
    if (!power_of_two(sector) || sector < 512 || sector > 4096 || little(boot + 11, 2) != sector ||
        !power_of_two(boot[13]) || boot[13] > 128 || sector * boot[13] > 65536) {
        return NTFS_UNSUPPORTED;
    }
    uint64_t sectors = little(boot + 40, 8);
    if (little(boot + 510, 2) != 0xaa55 || sectors == 0 || sectors > size / sector ||
        little(boot + 14, 2) != 0 || boot[16] != 0 || little(boot + 17, 2) != 0 ||
        little(boot + 19, 2) != 0 || little(boot + 22, 2) != 0 || little(boot + 32, 4) != 0) {
        return NTFS_INVALID;
    }
    volume->disk_size = sectors * sector;
    volume->cluster_size = sector * boot[13];
    volume->record_size = record_size(boot[64], volume->cluster_size);
    volume->index_size = record_size(boot[68], volume->cluster_size);
    if (!power_of_two(volume->record_size) || volume->record_size < NTFS_FIXUP_STRIDE ||
        volume->record_size > NTFS_MAX_RECORD || !power_of_two(volume->index_size) ||
        volume->index_size < NTFS_FIXUP_STRIDE || volume->index_size > NTFS_MAX_RECORD) {
        return NTFS_UNSUPPORTED;
    }
    uint64_t mft_cluster = little(boot + 48, 8);
    if (mft_cluster == 0 || mft_cluster >= volume->disk_size / volume->cluster_size) {
        return NTFS_INVALID;
    }
    uint64_t mft_offset = mft_cluster * volume->cluster_size;
    status = read_range(volume, mft_offset, volume->record, volume->record_size);
    if (status != NTFS_OK) {
        return status;
    }
    status = parse_file(volume, 0, false);
    ntfs_attributes attrs;
    if (status == NTFS_OK) {
        status = read_attributes(volume->record, &attrs, NULL, false);
    }
    if (status == NTFS_OK) {
        status = decode_stream(volume, &attrs.data, &volume->mft);
    }
    if (status != NTFS_OK) {
        return status;
    }
    if (volume->mft.runs[0].disk_offset != mft_offset || volume->mft.runs[0].length < volume->record_size ||
        volume->mft.size % volume->record_size != 0 || volume->mft.initialized % volume->record_size != 0) {
        return NTFS_INVALID;
    }
    status = read_record(volume, NTFS_VOLUME_RECORD, false, false);
    if (status == NTFS_OK) {
        status = read_attributes(volume->record, &attrs, NULL, false);
    }
    if (status != NTFS_OK) {
        return status;
    }
    if (!resident(&attrs.info, 12) || attrs.info.value[8] != 3 || attrs.info.value[9] != 1 ||
        little(attrs.info.value + 10, 2) != expected_flags) {
        return NTFS_UNSUPPORTED;
    }
    status = read_record(volume, NTFS_UPCASE_RECORD, false, false);
    if (status == NTFS_OK) {
        status = read_attributes(volume->record, &attrs, NULL, true);
    }
    if (status == NTFS_OK) {
        status = decode_stream(volume, &attrs.data, &volume->upcase);
    }
    if (status != NTFS_OK) {
        return status;
    }
    if (volume->upcase.size != NTFS_UPCASE_SIZE || volume->upcase.initialized != NTFS_UPCASE_SIZE) {
        return NTFS_UNSUPPORTED;
    }
    volume->upcase_offset = UINT64_MAX;
    status = upcase_page(volume, 0);
    if (status != NTFS_OK) {
        return status;
    }
    for (uint16_t character = 0; character < 128; ++character) {
        if (little(volume->upcase_page + 2 * character, 2) != ascii_upcase(character)) {
            return NTFS_UNSUPPORTED;
        }
    }
    status = read_record(volume, NTFS_ROOT_RECORD, false, true);
    if (status == NTFS_OK) {
        volume->root = (little(volume->record + 16, 2) << 48) | NTFS_ROOT_RECORD;
    }
    return status;
}

static ntfs_status match_name(ntfs_volume *volume, ntfs_lookup *lookup, const uint8_t *entry,
                              const uint8_t *key, size_t length)
{
    if (!file_name(key, length) || little(key, 8) != lookup->directory) {
        return NTFS_INVALID;
    }
    if (key[64] != lookup->name_length) {
        return NTFS_OK;
    }
    bool ascii = true;
    const uint8_t *spelling = key + NTFS_NAME_HEADER;
    for (size_t index = 0; index < lookup->name_length; ++index) {
        uint16_t character = (uint16_t)little(spelling + 2 * index, 2);
        if (character < 128) {
            character = ascii_upcase(character);
        } else {
            ascii = false;
            uint32_t offset = 2u * character;
            size_t within = offset % sizeof(volume->upcase_page);
            ntfs_status status = upcase_page(volume, offset - within);
            if (status != NTFS_OK) {
                return status;
            }
            character = (uint16_t)little(volume->upcase_page + within, 2);
        }
        if (character != ascii_upcase((uint8_t)lookup->name[index])) {
            return NTFS_OK;
        }
    }
    if (!ascii || key[65] == NTFS_DOS_NAME || (little(key + 56, 4) & NTFS_SPECIAL_FILE) != 0) {
        return NTFS_UNSUPPORTED;
    }
    uint64_t reference = little(entry, 8);
    uint64_t number = reference & NTFS_RECORD_NUMBER;
    if (lookup->match.reference != 0 || number < 16 || number == (lookup->directory & NTFS_RECORD_NUMBER)) {
        return NTFS_INVALID;
    }
    lookup->match.reference = reference;
    lookup->match.name_space = key[65];
    for (size_t index = 0; index < lookup->name_length * 2; ++index) {
        lookup->match.spelling[index] = spelling[index];
    }
    return NTFS_OK;
}

static ntfs_status queue_block(ntfs_volume *volume, ntfs_lookup *lookup, uint64_t vcn)
{
    if (lookup->blocks == 0 || vcn >= (uint64_t)lookup->blocks * volume->index_size / lookup->vcn_unit) {
        return NTFS_INVALID;
    }
    uint64_t offset = vcn * lookup->vcn_unit;
    if (offset % volume->index_size != 0) {
        return NTFS_INVALID;
    }
    size_t block = (size_t)(offset / volume->index_size);
    uint8_t bit = (uint8_t)(1u << (block % 8));
    if ((volume->index_bitmap[block / 8] & bit) == 0 || (volume->index_seen[block / 8] & bit) != 0) {
        return NTFS_INVALID;
    }
    volume->index_seen[block / 8] |= bit;
    volume->index_pending[lookup->queued++] = (uint16_t)block;
    return NTFS_OK;
}

static ntfs_status scan_index(ntfs_volume *volume, ntfs_lookup *lookup, const uint8_t *header, size_t capacity)
{
    size_t pos = (size_t)little(header, 4);
    size_t used = (size_t)little(header + 4, 4);
    size_t allocated = (size_t)little(header + 8, 4);
    if (pos < 16 || pos > used || used > allocated || allocated > capacity || (pos & 7) != 0 || header[12] > 1) {
        return NTFS_INVALID;
    }
    bool branch = header[12] != 0;
    while (used - pos >= 16) {
        const uint8_t *entry = header + pos;
        size_t length = (size_t)little(entry + 8, 2);
        size_t key_length = (size_t)little(entry + 10, 2);
        unsigned flags = (unsigned)little(entry + 12, 2);
        size_t overhead = branch ? 24 : 16;
        if (length < overhead || length > used - pos || (length & 7) != 0 || key_length > length - overhead ||
            (flags & ~3u) != 0 || ((flags & NTFS_INDEX_CHILD) != 0) != branch) {
            return NTFS_INVALID;
        }
        pos += length;
        if (branch) {
            ntfs_status status = queue_block(volume, lookup, little(entry + length - 8, 8));
            if (status != NTFS_OK) {
                return status;
            }
        }
        if ((flags & NTFS_INDEX_END) != 0) {
            return pos == used && key_length == 0 ? NTFS_OK : NTFS_INVALID;
        }
        ntfs_status status = match_name(volume, lookup, entry, entry + 16, key_length);
        if (status != NTFS_OK) {
            return status;
        }
    }
    return NTFS_INVALID;
}

static ntfs_status index_setup(ntfs_volume *volume, ntfs_lookup *lookup, const ntfs_attributes *attrs)
{
    const ntfs_attribute *bitmap = &attrs->bitmap;
    if (bitmap->header == NULL || attrs->allocation.header == NULL) {
        return NTFS_INVALID;
    }
    uint64_t size = bitmap->length;
    if (bitmap->header[8] != 0) {
        ntfs_status status = decode_stream(volume, bitmap, &volume->index);
        if (status != NTFS_OK) {
            return status;
        }
        size = volume->index.size;
    }
    if (size > sizeof(volume->index_bitmap)) {
        return NTFS_LIMIT;
    }
    if (bitmap->header[8] != 0) {
        ntfs_status status = stream_read(volume, &volume->index, 0, volume->index_bitmap, (size_t)size);
        if (status != NTFS_OK) {
            return status;
        }
    } else {
        for (size_t index = 0; index < size; ++index) {
            volume->index_bitmap[index] = bitmap->value[index];
        }
    }
    ntfs_status status = decode_stream(volume, &attrs->allocation, &volume->index);
    if (status != NTFS_OK) {
        return status;
    }
    uint64_t blocks = volume->index.size / volume->index_size;
    if (blocks > NTFS_MAX_INDEX_BLOCKS) {
        return NTFS_LIMIT;
    }
    if (blocks == 0 || volume->index.size % volume->index_size != 0 || size * 8 < blocks) {
        return NTFS_INVALID;
    }
    for (size_t block = (size_t)blocks; block < size * 8; ++block) {
        if ((volume->index_bitmap[block / 8] & (1u << (block % 8))) != 0) {
            return NTFS_INVALID;
        }
    }
    lookup->blocks = (size_t)blocks;
    lookup->vcn_unit = volume->cluster_size <= volume->index_size ? volume->cluster_size : NTFS_FIXUP_STRIDE;
    for (size_t index = 0; index < (lookup->blocks + 7) / 8; ++index) {
        volume->index_seen[index] = 0;
    }
    return NTFS_OK;
}

static ntfs_status lookup_index(ntfs_volume *volume, ntfs_lookup *lookup, const ntfs_attributes *attrs)
{
    if (!resident(&attrs->root, 32)) {
        return NTFS_INVALID;
    }
    const uint8_t *root = attrs->root.value;
    if (little(root, 4) != NTFS_ATTR_NAME || little(root + 4, 4) != 1 || little(root + 8, 4) != volume->index_size) {
        return NTFS_UNSUPPORTED;
    }
    if (root[28] == 1) {
        ntfs_status status = index_setup(volume, lookup, attrs);
        if (status != NTFS_OK) {
            return status;
        }
    } else if (attrs->allocation.header != NULL || attrs->bitmap.header != NULL) {
        return NTFS_INVALID;
    }
    ntfs_status status = scan_index(volume, lookup, root + 16, attrs->root.length - 16);
    if (status != NTFS_OK) {
        return status;
    }
    for (size_t index = 0; index < lookup->queued; ++index) {
        uint64_t offset = (uint64_t)volume->index_pending[index] * volume->index_size;
        uint8_t *block = volume->index_block;
        status = stream_read(volume, &volume->index, offset, block, volume->index_size);
        if (status != NTFS_OK) {
            return status;
        }
        size_t first = NTFS_INDEX_HEADER + (size_t)little(block + NTFS_INDEX_HEADER, 4);
        if (little(block + 16, 8) != offset / lookup->vcn_unit || first < NTFS_INDEX_HEADER + 16 ||
            !fix_record(block, volume->index_size, "INDX", NTFS_INDEX_HEADER + 16, first)) {
            return NTFS_INVALID;
        }
        status = scan_index(volume, lookup, block + NTFS_INDEX_HEADER, volume->index_size - NTFS_INDEX_HEADER);
        if (status != NTFS_OK) {
            return status;
        }
    }
    if (!layer_equal(volume->index_seen, volume->index_bitmap, (lookup->blocks + 7) / 8)) {
        return NTFS_INVALID;
    }
    return lookup->match.reference != 0 ? NTFS_OK : NTFS_MISSING;
}

static ntfs_status find_child(ntfs_volume *volume, uint64_t directory, const char *name, size_t length,
                              uint64_t *reference, ntfs_stream *stream)
{
    if ((stream == NULL) == (reference == NULL) || length == 0 || length > LAYER_NAME_MAX) {
        return NTFS_INVALID;
    }
    ntfs_status status = read_record(volume, directory, true, true);
    ntfs_attributes attrs;
    if (status == NTFS_OK) {
        status = read_attributes(volume->record, &attrs, NULL, false);
    }
    if (status == NTFS_OK) {
        status = ordinary(&attrs);
    }
    if (status != NTFS_OK) {
        return status;
    }
    ntfs_lookup lookup = {.directory = directory, .name = name, .name_length = length};
    status = lookup_index(volume, &lookup, &attrs);
    if (status == NTFS_OK) {
        status = read_record(volume, lookup.match.reference, true, stream == NULL);
    }
    if (status == NTFS_OK) {
        status = read_attributes(volume->record, &attrs, &lookup, false);
    }
    if (status == NTFS_OK) {
        status = ordinary(&attrs);
    }
    if (status != NTFS_OK) {
        return status;
    }
    if (stream == NULL) {
        if (!resident(&attrs.root, 32) || attrs.data.header != NULL) {
            return NTFS_UNSUPPORTED;
        }
        if (reference != NULL) {
            *reference = lookup.match.reference;
        }
        return NTFS_OK;
    }
    if (attrs.root.header != NULL || attrs.allocation.header != NULL || attrs.bitmap.header != NULL) {
        return NTFS_UNSUPPORTED;
    }
    status = decode_stream(volume, &attrs.data, stream);
    if (status == NTFS_OK && (stream->size == 0 || stream->size != stream->initialized)) {
        return NTFS_UNSUPPORTED;
    }
    return status;
}

ntfs_status ntfs_find_directory(ntfs_volume *volume, const char *path, uint64_t *directory)
{
    uint64_t parent = volume->root;
    const char *start = path + 1;
    for (const char *next = start;; ++next) {
        if (*next != '\\' && *next != '\0') {
            continue;
        }
        ntfs_status status = find_child(volume, parent, start, (size_t)(next - start), &parent, NULL);
        if (status != NTFS_OK) {
            return status;
        }
        if (*next == '\0') {
            *directory = parent;
            return NTFS_OK;
        }
        start = next + 1;
    }
}

ntfs_status ntfs_open_file(ntfs_volume *volume, uint64_t directory, const char *name, ntfs_stream *stream)
{
    size_t length = 0;
    while (name[length] != '\0') {
        ++length;
    }
    return find_child(volume, directory, name, length, NULL, stream);
}
