#include "fat_source.h"

#define FAT_END UINT32_MAX
#define FAT_DIR 0x10u
#define FAT_LABEL 0x08u
#define FAT_LONG_NAME 0x0fu

static uint32_t little(const uint8_t *bytes, size_t count)
{
    uint32_t result = 0;
    while (count != 0) {
        result = (result << 8) | bytes[--count];
    }
    return result;
}

static bool power_of_two(uint32_t number)
{
    return number != 0 && (number & (number - 1)) == 0;
}

static bool valid_cluster(const fat_volume *volume, uint32_t cluster)
{
    uint32_t reserved = volume->bits == 12 ? 0xff0 : volume->bits == 16 ? 0xfff0 : 0x0ffffff0;
    return cluster >= 2 && cluster - 2 < volume->cluster_count && cluster < reserved;
}

fat_status fat_mount(fat_volume *volume, fat_read_at read, void *context, uint64_t disk_size)
{
    uint8_t boot[512];
    if (disk_size < sizeof(boot) || read(context, 0, boot, sizeof(boot)) != 0) {
        return FAT_IO_ERROR;
    }
    uint32_t sector = little(boot + 11, 2);
    uint32_t per_cluster = boot[13];
    uint32_t reserved = little(boot + 14, 2);
    uint32_t fats = boot[16];
    if (!((boot[0] == 0xeb && boot[2] == 0x90) || boot[0] == 0xe9) ||
        boot[510] != 0x55 || boot[511] != 0xaa || !power_of_two(sector) || sector < 512 || sector > 4096 ||
        !power_of_two(per_cluster) || per_cluster > 128 || reserved == 0 || fats == 0 || fats > 2) {
        return FAT_UNRECOGNIZED;
    }
    uint32_t root_entries = little(boot + 17, 2);
    uint32_t total = little(boot + 19, 2);
    if (total == 0) {
        total = little(boot + 32, 4);
    }
    uint32_t sectors_per_fat = little(boot + 22, 2);
    if (sectors_per_fat == 0) {
        sectors_per_fat = little(boot + 36, 4);
    }
    uint64_t root_sector = reserved + (uint64_t)fats * sectors_per_fat;
    uint64_t data_sector = root_sector + ((uint64_t)root_entries * 32 + sector - 1) / sector;
    if (sectors_per_fat == 0 || total <= data_sector || total > disk_size / sector) {
        return FAT_INVALID;
    }
    uint32_t cluster_count = (uint32_t)((total - data_sector) / per_cluster);
    uint8_t bits = cluster_count < 4085 ? 12 : cluster_count < 65525 ? 16 : 32;
    if (cluster_count == 0 || cluster_count > 0x0fffffee ||
        (uint64_t)(cluster_count + 2) * bits > (uint64_t)sectors_per_fat * sector * 8) {
        return FAT_INVALID;
    }
    uint32_t active_fat = 0;
    uint32_t root_cluster = 0;
    if (bits == 32) {
        uint32_t flags = little(boot + 40, 2);
        if ((flags & 0x80) != 0) {
            active_fat = flags & 15;
        }
        root_cluster = little(boot + 44, 4);
        if (root_entries != 0 || little(boot + 22, 2) != 0 || little(boot + 42, 2) != 0 || active_fat >= fats) {
            return FAT_INVALID;
        }
    } else if (root_entries == 0 || little(boot + 22, 2) == 0) {
        return FAT_INVALID;
    }

    volume->read = read;
    volume->context = context;
    volume->fat_size = (uint64_t)sectors_per_fat * sector;
    volume->fat_offset = (uint64_t)reserved * sector + active_fat * volume->fat_size;
    volume->root_offset = root_sector * sector;
    volume->data_offset = data_sector * sector;
    volume->root_cluster = root_cluster;
    volume->root_entries = root_entries;
    volume->cluster_size = sector * per_cluster;
    volume->cluster_count = cluster_count;
    volume->bits = bits;
    volume->cached_offset = UINT64_MAX;
    return bits == 32 && !valid_cluster(volume, root_cluster) ? FAT_INVALID : FAT_OK;
}

static uint64_t cluster_offset(const fat_volume *volume, uint32_t cluster)
{
    return volume->data_offset + (uint64_t)(cluster - 2) * volume->cluster_size;
}

static fat_status read_fat(fat_volume *volume, uint64_t offset, uint8_t *output, size_t length)
{
    if (offset > volume->fat_size || length > volume->fat_size - offset) {
        return FAT_INVALID;
    }
    for (size_t index = 0; index < length; ++index, ++offset) {
        uint64_t page = offset & ~(uint64_t)(sizeof(volume->fat_cache) - 1);
        if (page != volume->cached_offset) {
            uint64_t remaining = volume->fat_size - page;
            size_t request = remaining < sizeof(volume->fat_cache) ? (size_t)remaining : sizeof(volume->fat_cache);
            if (volume->read(volume->context, volume->fat_offset + page, volume->fat_cache, request) != 0) {
                return FAT_IO_ERROR;
            }
            volume->cached_offset = page;
        }
        output[index] = volume->fat_cache[offset - page];
    }
    return FAT_OK;
}

static fat_status next_cluster(fat_volume *volume, uint32_t cluster, uint32_t *next)
{
    if (!valid_cluster(volume, cluster)) {
        return FAT_INVALID;
    }
    uint8_t bytes[4];
    size_t size = volume->bits == 32 ? 4 : 2;
    fat_status status = read_fat(volume, (uint64_t)cluster * volume->bits / 8, bytes, size);
    if (status != FAT_OK) {
        return status;
    }
    uint32_t raw = little(bytes, size);
    uint32_t end;
    if (volume->bits == 12) {
        raw = (raw >> ((cluster & 1) * 4)) & 0xfff;
        end = 0xff8;
    } else if (volume->bits == 16) {
        end = 0xfff8;
    } else {
        raw &= 0x0fffffff;
        end = 0x0ffffff8;
    }
    if (raw >= end) {
        *next = FAT_END;
        return FAT_OK;
    }
    if (!valid_cluster(volume, raw)) {
        return FAT_INVALID;
    }
    *next = raw;
    return FAT_OK;
}

typedef struct {
    uint16_t text[260];
    uint8_t total;
    uint8_t next;
    uint8_t checksum;
} fat_long_name;

static uint16_t fold(uint16_t token)
{
    return token >= 'A' && token <= 'Z' ? (uint16_t)(token + ('a' - 'A')) : token;
}

static uint8_t short_checksum(const uint8_t *entry)
{
    uint8_t sum = 0;
    for (size_t index = 0; index < 11; ++index) {
        sum = (uint8_t)((sum >> 1) + ((sum & 1u) << 7) + entry[index]);
    }
    return sum;
}

static void long_name_entry(fat_long_name *name, const uint8_t *entry)
{
    static const uint8_t fields[] = {1, 3, 5, 7, 9, 14, 16, 18, 20, 22, 24, 28, 30};
    uint8_t sequence = entry[0] & 0x3f;
    if ((entry[0] & 0x40) != 0) {
        name->total = name->next = sequence;
        name->checksum = entry[13];
    }
    if (sequence == 0 || sequence > 20 || sequence != name->next || entry[12] != 0 ||
        little(entry + 26, 2) != 0 || entry[13] != name->checksum || (entry[0] & 0x80) != 0) {
        name->total = name->next = 0;
        return;
    }
    for (size_t index = 0; index < sizeof(fields); ++index) {
        name->text[(sequence - 1) * 13 + index] = (uint16_t)little(entry + fields[index], 2);
    }
    --name->next;
}

static bool matching_name(const fat_long_name *lfn, const uint8_t *entry, const char *name, size_t length)
{
    if (lfn->total != 0 && lfn->next == 0 && lfn->checksum == short_checksum(entry)) {
        size_t capacity = (size_t)lfn->total * 13;
        if (length > capacity || (length != capacity && lfn->text[length] != 0)) {
            return false;
        }
        for (size_t index = 0; index < length; ++index) {
            if (fold(lfn->text[index]) != fold((uint8_t)name[index])) {
                return false;
            }
        }
        return true;
    }

    size_t stem = 8;
    size_t extension = 3;
    while (stem != 0 && entry[stem - 1] == ' ') {
        --stem;
    }
    while (extension != 0 && entry[8 + extension - 1] == ' ') {
        --extension;
    }
    if (length != stem + (extension != 0 ? extension + 1 : 0)) {
        return false;
    }
    for (size_t index = 0; index < stem; ++index) {
        if (fold(entry[index]) != fold((uint8_t)name[index])) {
            return false;
        }
    }
    if (extension != 0 && name[stem] != '.') {
        return false;
    }
    for (size_t index = 0; index < extension; ++index) {
        if (fold(entry[8 + index]) != fold((uint8_t)name[stem + 1 + index])) {
            return false;
        }
    }
    return true;
}

typedef struct {
    uint32_t cluster;
    uint32_t size;
    uint8_t attributes;
} fat_entry;

static fat_status find_entry(fat_volume *volume, uint32_t directory, const char *name, size_t length, fat_entry *result)
{
    fat_long_name lfn;
    lfn.total = lfn.next = lfn.checksum = 0;
    if (directory == 0) {
        directory = volume->root_cluster;
    }
    uint32_t checkpoint = directory;
    uint32_t interval = 1;
    uint32_t steps = 0;
    uint32_t budget = volume->cluster_count;
    uint8_t block[512];
    bool found = false;
    for (;;) {
        bool fixed_root = directory == 0;
        if (!fixed_root && (budget-- == 0 || !valid_cluster(volume, directory))) {
            return FAT_INVALID;
        }
        uint64_t start = fixed_root ? volume->root_offset : cluster_offset(volume, directory);
        uint32_t limit = fixed_root ? volume->root_entries * 32 : volume->cluster_size;
        for (uint32_t offset = 0; offset < limit;) {
            uint32_t remaining = limit - offset;
            uint32_t size = remaining < sizeof(block) ? remaining : sizeof(block);
            if (volume->read(volume->context, start + offset, block, size) != 0) {
                return FAT_IO_ERROR;
            }
            for (size_t index = 0; index < size; index += 32) {
                const uint8_t *entry = block + index;
                if (entry[0] == 0) {
                    return found ? FAT_OK : FAT_MISSING;
                }
                if (entry[0] != 0xe5 && entry[11] == FAT_LONG_NAME) {
                    long_name_entry(&lfn, entry);
                    continue;
                }
                if (entry[0] != 0xe5 && (entry[11] & FAT_LABEL) == 0 && matching_name(&lfn, entry, name, length)) {
                    if (found) {
                        return FAT_INVALID;
                    }
                    found = true;
                    result->attributes = entry[11];
                    result->cluster = little(entry + 26, 2);
                    if (volume->bits == 32) {
                        result->cluster |= (little(entry + 20, 2) & 0xfff) << 16;
                    }
                    result->size = little(entry + 28, 4);
                }
                lfn.total = lfn.next = 0;
            }
            offset += size;
        }
        if (fixed_root) {
            return found ? FAT_OK : FAT_MISSING;
        }
        fat_status status = next_cluster(volume, directory, &directory);
        if (status != FAT_OK) {
            return status;
        }
        if (directory == FAT_END) {
            return found ? FAT_OK : FAT_MISSING;
        }
        if (directory == checkpoint) {
            return FAT_INVALID;
        }
        if (++steps == interval) {
            checkpoint = directory;
            steps = 0;
            interval *= 2;
        }
    }
}

fat_status fat_find_directory(fat_volume *volume, const char *path, uint32_t *directory)
{
    *directory = 0;
    while (*path == '\\') {
        const char *name = ++path;
        while (*path != '\\' && *path != '\0') {
            ++path;
        }
        fat_entry entry;
        fat_status status = find_entry(volume, *directory, name, (size_t)(path - name), &entry);
        if (status != FAT_OK) {
            return status;
        }
        if ((entry.attributes & FAT_DIR) == 0 || !valid_cluster(volume, entry.cluster)) {
            return FAT_INVALID;
        }
        *directory = entry.cluster;
    }
    return *path == '\0' ? FAT_OK : FAT_INVALID;
}

fat_status fat_find_file(fat_volume *volume, uint32_t directory, const char *name, uint64_t size, uint32_t *first)
{
    size_t length = 0;
    while (name[length] != '\0') {
        ++length;
    }
    fat_entry entry;
    fat_status status = find_entry(volume, directory, name, length, &entry);
    if (status != FAT_OK) {
        return status;
    }
    if ((entry.attributes & FAT_DIR) != 0 || entry.size != size || !valid_cluster(volume, entry.cluster)) {
        return FAT_INVALID;
    }
    *first = entry.cluster;
    return FAT_OK;
}

fat_status fat_build_map(fat_volume *volume, uint32_t first, uint32_t *clusters, size_t count)
{
    if (count == 0 || count > volume->cluster_count) {
        return FAT_INVALID;
    }
    for (size_t index = 0; index < count; ++index) {
        clusters[index] = first;
        fat_status status = next_cluster(volume, first, &first);
        if (status != FAT_OK) {
            return status;
        }
    }
    return first == FAT_END ? FAT_OK : FAT_INVALID;
}

int fat_read_file(const fat_volume *volume, const uint32_t *clusters, uint64_t size,
                  uint64_t offset, void *buffer, size_t length)
{
    if (offset > size || length > size - offset) {
        return -1;
    }
    uint8_t *output = buffer;
    while (length != 0) {
        size_t index = (size_t)(offset / volume->cluster_size);
        size_t inside = (size_t)(offset % volume->cluster_size);
        uint32_t cluster = clusters[index];
        size_t chunk = volume->cluster_size - inside;
        while (chunk < length && chunk < size - offset && clusters[index + 1] == cluster + 1) {
            chunk += volume->cluster_size;
            ++cluster;
            ++index;
        }
        if (chunk > length) {
            chunk = length;
        }
        uint64_t disk_offset = cluster_offset(volume, clusters[offset / volume->cluster_size]) + inside;
        if (volume->read(volume->context, disk_offset, output, chunk) != 0) {
            return -1;
        }
        length -= chunk;
        output += chunk;
        offset += chunk;
    }
    return 0;
}
