#include "efi_support.h"

const efi_guid efi_loaded_image_guid = {0x5b1b31a1, 0x9562, 0x11d2, {0x8e, 0x3f, 0x00, 0xa0, 0xc9, 0x69, 0x72, 0x3b}};
const efi_guid efi_device_path_guid = {0x09576e91, 0x6d3f, 0x11d2, {0x8e, 0x39, 0x00, 0xa0, 0xc9, 0x69, 0x72, 0x3b}};
const efi_guid efi_simple_fs_guid = {0x964e5b22, 0x6459, 0x11d2, {0x8e, 0x39, 0x00, 0xa0, 0xc9, 0x69, 0x72, 0x3b}};
const efi_guid efi_file_info_guid = {0x09576e92, 0x6d3f, 0x11d2, {0x8e, 0x39, 0x00, 0xa0, 0xc9, 0x69, 0x72, 0x3b}};
const efi_guid efi_block_io_guid = {0x964e5b21, 0x6459, 0x11d2, {0x8e, 0x39, 0x00, 0xa0, 0xc9, 0x69, 0x72, 0x3b}};
const efi_guid efi_disk_io_guid = {0xce345171, 0xba0b, 0x11d2, {0x8e, 0x4f, 0x00, 0xa0, 0xc9, 0x69, 0x72, 0x3b}};
const efi_guid efi_partition_info_guid = {0x8cf2f62c, 0xbc9b, 0x4821, {0x80, 0x8d, 0xec, 0x9e, 0xc4, 0x21, 0xa1, 0xa0}};

const uint8_t *efi_get_path(efi_boot_services *bs, efi_handle handle, size_t *size)
{
    void *path = NULL;
    if (bs->handle_protocol(handle, &efi_device_path_guid, &path) != EFI_SUCCESS) {
        *size = 0;
        return NULL;
    }
    *size = layer_path_size(path, LAYER_PATH_MAX);
    return *size != 0 ? path : NULL;
}

efi_status efi_open_root(efi_boot_services *bs, efi_handle handle, efi_file **root)
{
    void *interface = NULL;
    efi_status status = bs->handle_protocol(handle, &efi_simple_fs_guid, &interface);
    if (status != EFI_SUCCESS || interface == NULL) {
        return status != EFI_SUCCESS ? status : EFI_UNSUPPORTED;
    }
    efi_simple_fs *fs = interface;
    return fs->open_volume(fs, root);
}

efi_status efi_close_file(efi_file *file, efi_status status)
{
    if (file == NULL) {
        return status;
    }
    efi_status close_status = file->close(file);
    return status != EFI_SUCCESS ? status : close_status;
}

void efi_widen(uint16_t *out, const char *ascii)
{
    while (*ascii != '\0') {
        *out++ = (uint8_t)*ascii++;
    }
    *out = 0;
}

efi_status efi_get_info(efi_file *file, efi_file_info *info)
{
    size_t size = sizeof(*info);
    efi_status status = file->get_info(file, &efi_file_info_guid, &size, info);
    if (status != EFI_SUCCESS) {
        return status;
    }
    if (size > sizeof(*info) || size < offsetof(efi_file_info, name) + sizeof(uint16_t) ||
        info->size > size || info->size < offsetof(efi_file_info, name) + sizeof(uint16_t)) {
        return EFI_VOLUME_CORRUPTED;
    }
    size_t count = (size_t)(info->size - offsetof(efi_file_info, name)) / sizeof(uint16_t);
    for (size_t index = 0; index < count; ++index) {
        if (info->name[index] == 0) {
            return EFI_SUCCESS;
        }
    }
    return EFI_VOLUME_CORRUPTED;
}

efi_status efi_read_exact(efi_file *file, void *buffer, size_t size)
{
    uint8_t *next = buffer;
    while (size != 0) {
        size_t request = size > (1u << 20) ? 1u << 20 : size;
        size_t count = request;
        efi_status status = file->read(file, &count, next);
        if (status != EFI_SUCCESS) {
            return status;
        }
        if (count == 0 || count > request) {
            return EFI_VOLUME_CORRUPTED;
        }
        next += count;
        size -= count;
    }
    return EFI_SUCCESS;
}

efi_status efi_expect_eof(efi_file *file)
{
    size_t count = 1;
    uint8_t byte;
    efi_status status = file->read(file, &count, &byte);
    return status == EFI_SUCCESS && count != 0 ? EFI_VOLUME_CORRUPTED : status;
}

bool efi_logical_partition(efi_boot_services *bs, efi_handle handle)
{
    void *interface = NULL;
    if (bs->handle_protocol(handle, &efi_block_io_guid, &interface) != EFI_SUCCESS || interface == NULL) {
        return false;
    }
    const efi_block_io *block = interface;
    return block->media != NULL && block->media->media_present && block->media->logical_partition;
}

efi_status efi_require_gpt_data(efi_boot_services *bs, efi_handle handle, const uint8_t guid[16])
{
    static const efi_guid esp_type = {0xc12a7328, 0xf81f, 0x11d2, {0xba, 0x4b, 0x00, 0xa0, 0xc9, 0x3e, 0xc9, 0x3b}};
    static const efi_guid unused_type = {0};
    void *interface = NULL;
    if (bs->handle_protocol(handle, &efi_partition_info_guid, &interface) != EFI_SUCCESS || interface == NULL) {
        return EFI_ACCESS_DENIED;
    }
    const efi_partition_info_gpt *info = interface;
    if (info->type != 2 || info->system || layer_equal(&info->type_guid, &esp_type, sizeof(esp_type)) ||
        layer_equal(&info->type_guid, &unused_type, sizeof(unused_type)) ||
        !layer_equal(&info->unique_guid, guid, sizeof(info->unique_guid))) {
        return EFI_ACCESS_DENIED;
    }
    return EFI_SUCCESS;
}

efi_status efi_find_source(efi_boot_services *bs, efi_handle esp, const uint8_t guid[16], efi_handle *source)
{
    size_t esp_size;
    const uint8_t *esp_path = efi_get_path(bs, esp, &esp_size);
    if (esp_path == NULL || layer_gpt_path_matches(esp_path, esp_size, guid)) {
        return EFI_ACCESS_DENIED;
    }
    efi_handle *handles = NULL;
    size_t count = 0;
    efi_status status = bs->locate_handle_buffer(EFI_BY_PROTOCOL, &efi_block_io_guid, NULL, &count, &handles);
    if (status != EFI_SUCCESS) {
        return status;
    }
    efi_handle match = NULL;
    status = EFI_NOT_FOUND;
    for (size_t index = 0; index < count; ++index) {
        size_t size;
        const uint8_t *path = efi_get_path(bs, handles[index], &size);
        if (!layer_gpt_path_matches(path, size, guid)) {
            continue;
        }
        if (match != NULL || handles[index] == esp || (esp_size == size && layer_equal(esp_path, path, size))) {
            status = EFI_ACCESS_DENIED;
            break;
        }
        match = handles[index];
        status = EFI_SUCCESS;
    }
    bs->free_pool(handles);
    if (status != EFI_SUCCESS) {
        return status;
    }
    status = efi_require_gpt_data(bs, match, guid);
    if (status != EFI_SUCCESS) {
        return status;
    }
    void *interface = NULL;
    if (!efi_logical_partition(bs, match) ||
        bs->handle_protocol(match, &efi_disk_io_guid, &interface) != EFI_SUCCESS || interface == NULL ||
        ((const efi_disk_io *)interface)->read_disk == NULL) {
        return EFI_UNSUPPORTED;
    }
    *source = match;
    return EFI_SUCCESS;
}
