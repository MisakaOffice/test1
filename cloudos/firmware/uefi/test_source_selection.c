#include "efi_support.h"

#include <assert.h>
#include <stdio.h>
#include <string.h>

typedef struct {
    uint8_t path[52];
    efi_block_io_media media;
    efi_block_io block;
    bool disk_io;
    bool partition_info;
    struct {
        uint32_t revision, type;
        uint8_t system, reserved[7];
        uint8_t type_guid[16], unique_guid[16];
    } partition;
} device;

static const uint8_t target[16] = {0x34, 0x12, 0x56};
static const uint8_t esp_type[16] = {0x28, 0x73, 0x2a, 0xc1, 0x1f, 0xf8, 0xd2, 0x11,
                                     0xba, 0x4b, 0x00, 0xa0, 0xc9, 0x3e, 0xc9, 0x3b};
static device boot, data, other;
static efi_handle candidates[] = {&boot, &data, &other};
static size_t released;

static void configure_device(device *entry, uint8_t bus, const uint8_t guid[16])
{
    const uint8_t path[52] = {1, 1, 6, 0, 1, bus, 4, 1, 42, 0, 1,
                             [22] = 4, [46] = 2, 2, 0x7f, 0xff, 4, 0};
    memcpy(entry->path, path, sizeof(path));
    memcpy(entry->path + 30, guid, 16);
    entry->media = (efi_block_io_media){.media_present = 1, .logical_partition = 1, .block_size = 512};
    entry->block.media = &entry->media;
    entry->disk_io = true;
    entry->partition_info = true;
    entry->partition.revision = 0x1000;
    entry->partition.type = 2;
    entry->partition.type_guid[0] = 0xa2;
    memcpy(entry->partition.unique_guid, guid, 16);
}

static efi_status EFIAPI locate(efi_locate_search_type type, const efi_guid *guid, void *key,
                                size_t *count, efi_handle **handles)
{
    assert(type == EFI_BY_PROTOCOL && guid == &efi_block_io_guid && key == NULL);
    *count = sizeof(candidates) / sizeof(*candidates);
    *handles = candidates;
    return EFI_SUCCESS;
}

static efi_status EFIAPI free_handles(void *handles)
{
    assert(handles == candidates);
    ++released;
    return EFI_SUCCESS;
}

static efi_status EFIAPI read_disk(efi_disk_io *protocol, uint32_t media, uint64_t offset,
                                  size_t length, void *buffer)
{
    (void)protocol;
    (void)media;
    (void)offset;
    (void)length;
    (void)buffer;
    assert(!"source selection must not read the disk");
    return EFI_DEVICE_ERROR;
}

static efi_status EFIAPI protocol(efi_handle handle, const efi_guid *guid, void **interface)
{
    static efi_disk_io disk = {.read_disk = read_disk};
    device *entry = handle;
    if (guid == &efi_device_path_guid) {
        *interface = entry->path;
    } else if (guid == &efi_block_io_guid) {
        *interface = &entry->block;
    } else if (guid == &efi_disk_io_guid && entry->disk_io) {
        *interface = &disk;
    } else if (guid == &efi_partition_info_guid && entry->partition_info) {
        *interface = &entry->partition;
    } else {
        assert(guid != &efi_simple_fs_guid);
        return EFI_UNSUPPORTED;
    }
    return EFI_SUCCESS;
}

static void expect(efi_status status, efi_handle source)
{
    efi_boot_services services = {.locate_handle_buffer = locate, .handle_protocol = protocol,
                                  .free_pool = free_handles};
    efi_handle found = NULL;
    size_t before = released;
    assert(efi_find_source(&services, &boot, target, &found) == status);
    assert(found == source && released == before + (layer_equal(boot.path + 30, target, 16) ? 0u : 1u));
}

int main(void)
{
    const uint8_t unrelated[16] = {0xb1};
    configure_device(&boot, 1, unrelated);
    configure_device(&data, 2, target);
    configure_device(&other, 3, unrelated);
    expect(EFI_SUCCESS, &data);
    data.disk_io = false;
    expect(EFI_UNSUPPORTED, NULL);
    data.disk_io = true;
    data.media.logical_partition = 0;
    expect(EFI_UNSUPPORTED, NULL);
    data.media.logical_partition = 1;
    memcpy(other.path + 30, target, 16);
    other.disk_io = false;
    expect(EFI_ACCESS_DENIED, NULL);
    memcpy(other.path + 30, unrelated, 16);
    memcpy(boot.path + 30, target, 16);
    expect(EFI_ACCESS_DENIED, NULL);
    memcpy(boot.path + 30, unrelated, 16);
    memcpy(data.partition.type_guid, esp_type, 16);
    expect(EFI_ACCESS_DENIED, NULL);
    data.partition.type_guid[0] = 0xa2;
    data.partition.system = 1;
    expect(EFI_ACCESS_DENIED, NULL);
    data.partition.system = 0;
    data.partition.unique_guid[0] ^= 1;
    expect(EFI_ACCESS_DENIED, NULL);
    data.partition.unique_guid[0] ^= 1;
    data.partition_info = false;
    expect(EFI_ACCESS_DENIED, NULL);
    memcpy(data.path + 30, unrelated, 16);
    expect(EFI_NOT_FOUND, NULL);
    puts("source selection host tests passed");
    return 0;
}
