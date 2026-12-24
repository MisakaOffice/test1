#ifndef CLOUDOS_NTFS_SOURCE_H
#define CLOUDOS_NTFS_SOURCE_H

#include "layerboot.h"

#define NTFS_MAX_RECORD 4096u
#define NTFS_MAX_RUNS 256u
#define NTFS_MAX_INDEX_BLOCKS 4096u

typedef int (*ntfs_read_at)(void *, uint64_t, void *, size_t);

typedef enum {
    NTFS_OK,
    NTFS_UNRECOGNIZED,
    NTFS_MISSING,
    NTFS_INVALID,
    NTFS_UNSUPPORTED,
    NTFS_LIMIT,
    NTFS_IO_ERROR
} ntfs_status;

typedef struct {
    uint64_t offset;
    uint64_t disk_offset;
    uint64_t length;
} ntfs_run;

typedef struct {
    uint64_t size;
    uint64_t initialized;
    size_t count;
    ntfs_run runs[NTFS_MAX_RUNS];
} ntfs_stream;

typedef struct {
    ntfs_read_at read;
    void *context;
    uint64_t disk_size;
    uint64_t root;
    uint32_t cluster_size;
    uint32_t record_size;
    uint32_t index_size;
    ntfs_stream mft;
    ntfs_stream upcase;
    ntfs_stream index;
    uint64_t upcase_offset;
    uint8_t upcase_page[512];
    uint8_t record[NTFS_MAX_RECORD];
    uint8_t index_block[NTFS_MAX_RECORD];
    uint8_t index_bitmap[NTFS_MAX_INDEX_BLOCKS / 8];
    uint8_t index_seen[NTFS_MAX_INDEX_BLOCKS / 8];
    uint16_t index_pending[NTFS_MAX_INDEX_BLOCKS];
} ntfs_volume;

ntfs_status ntfs_mount(ntfs_volume *volume, ntfs_read_at read, void *context, uint64_t size, uint32_t sector);
ntfs_status ntfs_mount_verified_cache(ntfs_volume *volume, ntfs_read_at read, void *context, uint64_t size, uint32_t sector, uint16_t expected_flags);
ntfs_status ntfs_find_directory(ntfs_volume *volume, const char *path, uint64_t *directory);
ntfs_status ntfs_open_file(ntfs_volume *volume, uint64_t directory, const char *name, ntfs_stream *stream);
int ntfs_read_file(const ntfs_volume *volume, const ntfs_stream *stream, uint64_t offset, void *out, size_t length);

#endif
