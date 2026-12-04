#include "virtual_disk.h"

#define FAT_MAP_BUDGET (256u * 1024u * 1024u)

_Static_assert(LAYER_MAX_CHAIN == CQ_MAX_CHAIN_DEPTH, "QCOW chain limit mismatch");
_Static_assert(sizeof(((cq_disk *)0)->backing_name) == LAYER_NAME_MAX + 1, "QCOW backing name limit mismatch");

static const efi_guid vendor_disk_guid = {0x5bda5319, 0x895d, 0x4ac1, {0x95, 0x0d, 0xc6, 0x64, 0x66, 0x44, 0xb2, 0x2c}};

static uint16_t lower_ascii(uint16_t byte)
{
    return byte >= 'A' && byte <= 'Z' ? (uint16_t)(byte + ('a' - 'A')) : byte;
}

static bool actual_name(const uint16_t *actual, const char *name)
{
    while (*name != '\0' && lower_ascii(*actual) == lower_ascii((uint8_t)*name)) {
        ++actual;
        ++name;
    }
    return *name == '\0' && *actual == 0;
}

static int read_source_disk(void *context, uint64_t offset, void *buffer, size_t length)
{
    virtual_disk *disk = context;
    if (offset > disk->source_size || length > disk->source_size - offset) {
        return -1;
    }
    efi_disk_io *io = disk->source_io;
    return io->read_disk(io, disk->source_media, offset, length, buffer) == EFI_SUCCESS ? 0 : -1;
}

int image_read_at(void *context, uint64_t offset, void *buffer, size_t length)
{
    image_file *file = context;
    if (offset > file->size || length > file->size - offset) {
        return -1;
    }
    if (length == 0) {
        return 0;
    }
    if (file->fat != NULL) {
        return fat_read_file(file->fat, file->map, file->size, offset, buffer, length);
    }
    if (file->ntfs != NULL) {
        return ntfs_read_file(file->ntfs, &file->stream, offset, buffer, length);
    }
    if (file->file->set_position(file->file, offset) != EFI_SUCCESS) {
        return -1;
    }
    return efi_read_exact(file->file, buffer, length) == EFI_SUCCESS ? 0 : -1;
}

static efi_status fat_result(fat_status status)
{
    switch (status) {
    case FAT_OK:
        return EFI_SUCCESS;
    case FAT_MISSING:
        return EFI_NOT_FOUND;
    case FAT_IO_ERROR:
        return EFI_DEVICE_ERROR;
    default:
        return EFI_VOLUME_CORRUPTED;
    }
}

static efi_status ntfs_result(ntfs_status status)
{
    switch (status) {
    case NTFS_OK:
        return EFI_SUCCESS;
    case NTFS_MISSING:
        return EFI_NOT_FOUND;
    case NTFS_UNRECOGNIZED:
    case NTFS_UNSUPPORTED:
        return EFI_UNSUPPORTED;
    case NTFS_LIMIT:
        return EFI_OUT_OF_RESOURCES;
    case NTFS_IO_ERROR:
        return EFI_DEVICE_ERROR;
    default:
        return EFI_VOLUME_CORRUPTED;
    }
}

static efi_status probe_source(virtual_disk *disk, const char *directory, uint32_t *cluster, uint64_t *ntfs_dir)
{
    void *interface = NULL;
    efi_status status = disk->bs->handle_protocol(disk->source, &efi_block_io_guid, &interface);
    if (status != EFI_SUCCESS || interface == NULL) {
        return status != EFI_SUCCESS ? status : EFI_UNSUPPORTED;
    }
    const efi_block_io *block = interface;
    const efi_block_io_media *media = block->media;
    if (media == NULL || !media->media_present || !media->logical_partition || media->block_size == 0 ||
        media->last_block >= UINT64_MAX / media->block_size) {
        return EFI_UNSUPPORTED;
    }
    disk->source_media = media->media_id;
    disk->source_size = (media->last_block + 1) * media->block_size;
    interface = NULL;
    status = disk->bs->handle_protocol(disk->source, &efi_disk_io_guid, &interface);
    if (status != EFI_SUCCESS || interface == NULL || ((const efi_disk_io *)interface)->read_disk == NULL) {
        return status != EFI_SUCCESS ? status : EFI_UNSUPPORTED;
    }
    disk->source_io = interface;
    ntfs_status ntfs = ntfs_mount(&disk->ntfs, read_source_disk, disk, disk->source_size, media->block_size);
    if (ntfs != NTFS_UNRECOGNIZED) {
        if (ntfs == NTFS_OK) {
            ntfs = ntfs_find_directory(&disk->ntfs, directory, ntfs_dir);
        }
        return ntfs_result(ntfs);
    }
    fat_status fat = fat_mount(&disk->fat, read_source_disk, disk, disk->source_size);
    if (fat == FAT_UNRECOGNIZED) {
        return EFI_SUCCESS;
    }
    if (fat != FAT_OK) {
        return fat_result(fat);
    }
    return fat_result(fat_find_directory(&disk->fat, directory, cluster));
}

static efi_status map_image(virtual_disk *disk, image_file *file, uint32_t directory, const char *name, size_t *budget)
{
    uint32_t first;
    fat_status fat = fat_find_file(&disk->fat, directory, name, file->size, &first);
    if (fat != FAT_OK) {
        return fat_result(fat);
    }
    size_t count = (size_t)((file->size - 1) / disk->fat.cluster_size + 1);
    if (count > *budget / sizeof(*file->map)) {
        return EFI_OUT_OF_RESOURCES;
    }
    size_t bytes = count * sizeof(*file->map);
    void *allocation = NULL;
    efi_status status = disk->bs->allocate_pool(EFI_BOOT_SERVICES_DATA, bytes, &allocation);
    if (status != EFI_SUCCESS) {
        return status;
    }
    file->map = allocation;
    file->fat = &disk->fat;
    *budget -= bytes;
    return fat_result(fat_build_map(&disk->fat, first, file->map, count));
}

static efi_status open_sfs_directory(virtual_disk *disk, const char *directory)
{
    efi_status status = efi_open_root(disk->bs, disk->source, &disk->root);
    if (status != EFI_SUCCESS) {
        return status;
    }
    uint16_t path[LAYER_NAME_MAX + 1];
    efi_widen(path, directory);
    status = disk->root->open(disk->root, &disk->directory, path, EFI_FILE_MODE_READ, 0);
    if (status != EFI_SUCCESS) {
        return status;
    }
    efi_file_info info;
    status = efi_get_info(disk->directory, &info);
    if (status != EFI_SUCCESS || (info.attribute & EFI_FILE_DIRECTORY) == 0) {
        return status != EFI_SUCCESS ? status : EFI_INVALID_PARAMETER;
    }
    return EFI_SUCCESS;
}

static efi_status open_sfs_image(virtual_disk *disk, image_file *file, const char *name,
                                 uint32_t dir_cluster, size_t *map_budget)
{
    uint16_t path[LAYER_NAME_MAX + 1];
    efi_widen(path, name);
    efi_status status = disk->directory->open(disk->directory, &file->file, path, EFI_FILE_MODE_READ, 0);
    if (status != EFI_SUCCESS) {
        return status;
    }
    efi_file_info info;
    status = efi_get_info(file->file, &info);
    if (status != EFI_SUCCESS || (info.attribute & EFI_FILE_DIRECTORY) != 0 || info.file_size == 0 ||
        !actual_name(info.name, name)) {
        return status != EFI_SUCCESS ? status : EFI_VOLUME_CORRUPTED;
    }
    file->size = info.file_size;
    return disk->fat.bits != 0 ? map_image(disk, file, dir_cluster, name, map_budget) : EFI_SUCCESS;
}

efi_status virtual_disk_open(virtual_disk *disk, efi_handle source, const layer_config *config)
{
    if (!layer_valid_paths(config)) {
        return EFI_COMPROMISED_DATA;
    }
    if (disk->source != NULL) {
        return EFI_ALREADY_STARTED;
    }
    size_t path_size;
    const uint8_t *source_path = efi_get_path(disk->bs, source, &path_size);
    if (!layer_gpt_path_matches(source_path, path_size, config->volume)) {
        return EFI_ACCESS_DENIED;
    }
    efi_status status = efi_require_gpt_data(disk->bs, source, config->volume);
    if (status != EFI_SUCCESS) {
        return status;
    }
    disk->source = source;
    uint32_t dir_cluster = 0;
    uint64_t ntfs_dir = 0;
    status = probe_source(disk, config->dir, &dir_cluster, &ntfs_dir);
    if (status != EFI_SUCCESS) {
        return status;
    }
    if (ntfs_dir == 0) {
        status = open_sfs_directory(disk, config->dir);
        if (status != EFI_SUCCESS) {
            return status;
        }
    }

    layer_chain chain;
    chain.count = 0;
    const char *name = config->image;
    size_t map_budget = FAT_MAP_BUDGET;
    for (size_t index = 0; layer_chain_push(&chain, name); ++index) {
        image_file *file = disk->files + index;
        cq_disk *layer = disk->layers + index;
        if (ntfs_dir != 0) {
            status = ntfs_result(ntfs_open_file(&disk->ntfs, ntfs_dir, name, &file->stream));
            if (status == EFI_SUCCESS) {
                file->ntfs = &disk->ntfs;
                file->size = file->stream.size;
            }
        } else {
            status = open_sfs_image(disk, file, name, dir_cluster, &map_budget);
        }
        if (status != EFI_SUCCESS) {
            return status;
        }
        if (cq_open(layer, image_read_at, file, file->size) != 0 || layer->virtual_size == 0 ||
            layer->virtual_size % LAYER_BLOCK_SIZE != 0) {
            return EFI_VOLUME_CORRUPTED;
        }
        if (index != 0) {
            disk->layers[index - 1].parent = layer;
        }
        if (layer->backing_name[0] == '\0') {
            return EFI_SUCCESS;
        }
        name = layer->backing_name;
    }
    return EFI_COMPROMISED_DATA;
}

static virtual_disk *block_owner(efi_block_io *block)
{
    return (virtual_disk *)((uint8_t *)block - offsetof(virtual_disk, block));
}

static efi_status EFIAPI disk_reset(efi_block_io *block, efi_boolean extended)
{
    (void)extended;
    return block->media->media_present ? EFI_SUCCESS : EFI_NO_MEDIA;
}

static efi_status EFIAPI disk_read(efi_block_io *block, uint32_t media, uint64_t lba, size_t length, void *buffer)
{
    if (!block->media->media_present) {
        return EFI_NO_MEDIA;
    }
    if (media != block->media->media_id) {
        return EFI_MEDIA_CHANGED;
    }
    if (length == 0) {
        return EFI_SUCCESS;
    }
    if (length % LAYER_BLOCK_SIZE != 0) {
        return EFI_BAD_BUFFER_SIZE;
    }
    virtual_disk *disk = block_owner(block);
    uint64_t offset;
    if (buffer == NULL || !layer_block_offset(disk->layers[0].virtual_size, lba, length, &offset)) {
        return EFI_INVALID_PARAMETER;
    }
    if (disk->in_read) {
        return EFI_DEVICE_ERROR;
    }
    disk->in_read = true;
    int result = cq_read(disk->layers, offset, buffer, length);
    disk->in_read = false;
    return result == 0 ? EFI_SUCCESS : EFI_DEVICE_ERROR;
}

static efi_status EFIAPI disk_write(efi_block_io *block, uint32_t media, uint64_t lba, size_t length, void *buffer)
{
    (void)block;
    (void)media;
    (void)lba;
    (void)length;
    (void)buffer;
    return EFI_WRITE_PROTECTED;
}

static efi_status EFIAPI disk_flush(efi_block_io *block)
{
    (void)block;
    return EFI_SUCCESS;
}

efi_status virtual_disk_publish(virtual_disk *disk, efi_handle driver)
{
    if (disk->controller != NULL || disk->layers[0].virtual_size < LAYER_BLOCK_SIZE) {
        return EFI_INVALID_PARAMETER;
    }
    disk->media.media_id = 1;
    disk->media.media_present = 1;
    disk->media.read_only = 1;
    disk->media.block_size = LAYER_BLOCK_SIZE;
    disk->media.io_align = 1;
    disk->media.last_block = disk->layers[0].virtual_size / LAYER_BLOCK_SIZE - 1;
    disk->block.revision = UINT64_C(0x00010000);
    disk->block.media = &disk->media;
    disk->block.reset = disk_reset;
    disk->block.read_blocks = disk_read;
    disk->block.write_blocks = disk_write;
    disk->block.flush_blocks = disk_flush;

    disk->path[0] = 1;
    disk->path[1] = 4;
    disk->path[2] = 28;
    const uint8_t *guid = (const uint8_t *)&vendor_disk_guid;
    uintptr_t tag = (uintptr_t)driver;
    for (size_t index = 0; index < sizeof(vendor_disk_guid); ++index) {
        disk->path[4 + index] = guid[index];
    }
    for (size_t index = 0; index < sizeof(tag); ++index) {
        disk->path[20 + index] = (uint8_t)(tag >> (8 * index));
    }
    disk->path[28] = 0x7f;
    disk->path[29] = 0xff;
    disk->path[30] = 4;

    return disk->bs->install_multiple_protocol_interfaces(&disk->controller,
        &efi_device_path_guid, disk->path, &efi_block_io_guid, &disk->block, (void *)NULL);
}

static efi_status no_children(virtual_disk *disk)
{
    size_t count = 0;
    efi_handle *handles = NULL;
    efi_status status = disk->bs->locate_handle_buffer(EFI_BY_PROTOCOL, &efi_device_path_guid, NULL, &count, &handles);
    if (status == EFI_NOT_FOUND) {
        return EFI_SUCCESS;
    }
    if (status != EFI_SUCCESS) {
        return status;
    }
    status = EFI_SUCCESS;
    for (size_t index = 0; index < count; ++index) {
        size_t size;
        const uint8_t *path = efi_get_path(disk->bs, handles[index], &size);
        if (layer_path_is_child(disk->path, sizeof(disk->path), path, size)) {
            status = EFI_ACCESS_DENIED;
            break;
        }
    }
    disk->bs->free_pool(handles);
    return status;
}

static efi_status close_owned(efi_file **file)
{
    efi_status status = efi_close_file(*file, EFI_SUCCESS);
    if (status == EFI_SUCCESS) {
        *file = NULL;
    }
    return status;
}

efi_status virtual_disk_remove(virtual_disk *disk)
{
    efi_boot_services *bs = disk->bs;
    if (disk->controller != NULL) {
        efi_status status = bs->disconnect_controller(disk->controller, NULL, NULL);
        if (status != EFI_SUCCESS && status != EFI_NOT_FOUND) {
            return status;
        }
        status = no_children(disk);
        if (status != EFI_SUCCESS) {
            return status;
        }
        status = bs->uninstall_multiple_protocol_interfaces(disk->controller,
            &efi_device_path_guid, disk->path, &efi_block_io_guid, &disk->block, (void *)NULL);
        if (status != EFI_SUCCESS) {
            return status;
        }
        disk->controller = NULL;
    }
    efi_status result = EFI_SUCCESS;
    for (size_t index = LAYER_MAX_CHAIN; index != 0;) {
        image_file *file = disk->files + --index;
        efi_status status = close_owned(&file->file);
        if (status != EFI_SUCCESS) {
            result = status;
        }
        if (file->map != NULL) {
            status = bs->free_pool(file->map);
            if (status == EFI_SUCCESS) {
                file->map = NULL;
            } else {
                result = status;
            }
        }
        file->ntfs = NULL;
    }
    if (result == EFI_SUCCESS) {
        result = close_owned(&disk->directory);
    }
    if (result == EFI_SUCCESS) {
        result = close_owned(&disk->root);
    }
    if (result == EFI_SUCCESS) {
        disk->source_io = NULL;
    }
    return result;
}
