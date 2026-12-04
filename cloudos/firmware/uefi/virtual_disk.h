#ifndef CLOUDOS_VIRTUAL_DISK_H
#define CLOUDOS_VIRTUAL_DISK_H

#include "efi_support.h"
#include "fat_source.h"
#include "ntfs_source.h"
#include "../qcow2/qcow2.h"

typedef struct {
    efi_file *file;
    uint64_t size;
    const fat_volume *fat;
    uint32_t *map;
    const ntfs_volume *ntfs;
    ntfs_stream stream;
} image_file;

typedef struct {
    efi_boot_services *bs;
    efi_handle source;
    efi_handle controller;
    efi_file *root;
    efi_file *directory;
    efi_disk_io *source_io;
    uint32_t source_media;
    uint64_t source_size;
    fat_volume fat;
    ntfs_volume ntfs;
    image_file files[LAYER_MAX_CHAIN];
    cq_disk layers[LAYER_MAX_CHAIN];
    efi_block_io block;
    efi_block_io_media media;
    uint8_t path[32];
    bool in_read;
} virtual_disk;

typedef struct {
    efi_status (EFIAPI *attach)(efi_handle, const layer_config *, efi_handle *);
} layer_disk_control;

extern const efi_guid layer_disk_control_guid;

int image_read_at(void *context, uint64_t offset, void *buffer, size_t length);
efi_status virtual_disk_open(virtual_disk *disk, efi_handle source, const layer_config *config);
efi_status virtual_disk_publish(virtual_disk *disk, efi_handle driver);
efi_status virtual_disk_remove(virtual_disk *disk);

#endif
