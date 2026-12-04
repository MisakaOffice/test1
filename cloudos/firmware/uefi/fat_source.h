#ifndef CLOUDOS_FAT_SOURCE_H
#define CLOUDOS_FAT_SOURCE_H

#include "layerboot.h"

typedef int (*fat_read_at)(void *, uint64_t, void *, size_t);

typedef enum {
    FAT_OK,
    FAT_UNRECOGNIZED,
    FAT_MISSING,
    FAT_INVALID,
    FAT_IO_ERROR
} fat_status;

typedef struct {
    fat_read_at read;
    void *context;
    uint64_t fat_offset;
    uint64_t fat_size;
    uint64_t root_offset;
    uint64_t data_offset;
    uint32_t root_cluster;
    uint32_t root_entries;
    uint32_t cluster_size;
    uint32_t cluster_count;
    uint8_t bits;
    uint64_t cached_offset;
    uint8_t fat_cache[4096];
} fat_volume;

fat_status fat_mount(fat_volume *volume, fat_read_at read, void *context, uint64_t disk_size);
fat_status fat_find_directory(fat_volume *volume, const char *path, uint32_t *directory);
fat_status fat_find_file(fat_volume *volume, uint32_t directory, const char *name, uint64_t size, uint32_t *first);
fat_status fat_build_map(fat_volume *volume, uint32_t first, uint32_t *clusters, size_t count);
int fat_read_file(const fat_volume *volume, const uint32_t *clusters, uint64_t size,
                  uint64_t offset, void *buffer, size_t length);

#endif
