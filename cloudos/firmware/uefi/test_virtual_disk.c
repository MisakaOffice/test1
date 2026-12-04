#include "virtual_disk.h"

#include <assert.h>
#include <stdio.h>
#include <string.h>

static const efi_handle controller = (efi_handle)(uintptr_t)1;
static const efi_handle driver = (efi_handle)(uintptr_t)2;
static efi_status disconnect_status;
static efi_status uninstall_status;
static bool dependent_child;
static unsigned freed;
static unsigned uninstalled;
static uint8_t child_path[78];

static int read_at(void *context, uint64_t offset, void *buffer, size_t length)
{
    assert(context != NULL);
    assert(offset <= 2048 && length <= 2048 - offset);
    memcpy(buffer, (uint8_t *)context + offset, length);
    return 0;
}

static void write_be(uint8_t *bytes, size_t size, uint64_t number)
{
    while (size != 0) {
        bytes[--size] = (uint8_t)number;
        number >>= 8;
    }
}

static efi_status EFIAPI mock_disconnect(efi_handle handle, efi_handle binding, efi_handle child)
{
    assert(handle == controller && binding == NULL && child == NULL);
    return disconnect_status;
}

static efi_status EFIAPI mock_locate(efi_locate_search_type type, const efi_guid *guid, void *key,
                                   size_t *count, efi_handle **handles)
{
    assert(type == EFI_BY_PROTOCOL && guid != NULL && key == NULL && count != NULL && handles != NULL);
    if (dependent_child) {
        static efi_handle children[] = {(efi_handle)(uintptr_t)3};
        *count = 1;
        *handles = children;
        return EFI_SUCCESS;
    }
    return EFI_NOT_FOUND;
}

static efi_status EFIAPI mock_handle(efi_handle handle, const efi_guid *guid, void **interface)
{
    assert(handle == (efi_handle)(uintptr_t)3 && guid == &efi_device_path_guid);
    *interface = child_path;
    return EFI_SUCCESS;
}

static efi_status EFIAPI mock_free_pool(void *pointer)
{
    assert(pointer != NULL);
    return EFI_SUCCESS;
}

static efi_status EFIAPI mock_uninstall(efi_handle handle, ...)
{
    assert(handle == controller);
    ++uninstalled;
    return uninstall_status;
}

static efi_status EFIAPI mock_close(efi_file *file)
{
    assert(file != NULL);
    ++freed;
    return EFI_SUCCESS;
}

static void test_unload(void)
{
    efi_boot_services bs = {
        .disconnect_controller = mock_disconnect,
        .locate_handle_buffer = mock_locate,
        .uninstall_multiple_protocol_interfaces = mock_uninstall,
        .handle_protocol = mock_handle,
        .free_pool = mock_free_pool,
    };
    virtual_disk disk = {0};
    efi_file file = {.close = mock_close};
    disk.bs = &bs;
    disk.controller = controller;
    disk.files[0].file = &file;
    disconnect_status = EFI_ACCESS_DENIED;
    assert(virtual_disk_remove(&disk) == EFI_ACCESS_DENIED);
    assert(freed == 0 && uninstalled == 0 && disk.controller == controller);
    disconnect_status = EFI_NOT_FOUND;
    disk.path[0] = 1;
    disk.path[1] = 4;
    disk.path[2] = 28;
    disk.path[28] = 0x7f;
    disk.path[29] = 0xff;
    disk.path[30] = 4;
    memcpy(child_path, disk.path, 28);
    child_path[28] = 4;
    child_path[29] = 1;
    child_path[30] = 42;
    memcpy(child_path + 70, disk.path + 28, 4);
    dependent_child = true;
    assert(virtual_disk_remove(&disk) == EFI_ACCESS_DENIED);
    assert(freed == 0 && uninstalled == 0 && disk.controller == controller);
    dependent_child = false;
    uninstall_status = EFI_ACCESS_DENIED;
    assert(virtual_disk_remove(&disk) == EFI_ACCESS_DENIED);
    assert(freed == 0 && uninstalled == 1 && disk.controller == controller);
    uninstall_status = EFI_SUCCESS;
    assert(virtual_disk_remove(&disk) == EFI_SUCCESS);
    assert(freed == 1 && uninstalled == 2 && disk.controller == NULL);
    assert(virtual_disk_remove(&disk) == EFI_SUCCESS && freed == 1);
}

static unsigned read_requests;
static uint64_t positioned;
static bool short_file;

static efi_status EFIAPI mock_seek(efi_file *file, uint64_t offset)
{
    assert(file != NULL);
    positioned = offset;
    return EFI_SUCCESS;
}

static efi_status EFIAPI mock_read(efi_file *file, size_t *length, void *buffer)
{
    assert(file != NULL && *length <= 1u << 20);
    ++read_requests;
    if (short_file) {
        *length = 0;
    } else {
        memset(buffer, 0x75, *length);
        positioned += *length;
    }
    return EFI_SUCCESS;
}

static void test_source_read(void)
{
    efi_file file = {.set_position = mock_seek, .read = mock_read};
    image_file source = {.file = &file, .size = UINT64_C(1) << 36};
    uint8_t out[15] = {0};
    uint64_t large_offset = UINT64_C(5) << 30;
    assert(image_read_at(&source, large_offset, out, sizeof(out)) == 0);
    assert(read_requests == 1 && positioned == large_offset + sizeof(out) && out[0] == 0x75);
    assert(image_read_at(&source, source.size - 1, out, sizeof(out)) != 0);
    assert(read_requests == 1);
    short_file = true;
    assert(image_read_at(&source, large_offset, out, sizeof(out)) != 0);
}

static void test_attach_rejects_invalid_paths(void)
{
    virtual_disk disk = {0};
    layer_config invalid = {.dir = "\\..\\data", .image = "active.qcow2"};
    assert(virtual_disk_open(&disk, controller, &invalid) == EFI_COMPROMISED_DATA);
    assert(disk.source == NULL);
    memset(invalid.dir, 'x', sizeof(invalid.dir));
    invalid.dir[0] = '\\';
    assert(virtual_disk_open(&disk, controller, &invalid) == EFI_COMPROMISED_DATA);
    strcpy(invalid.dir, "\\data");
    strcpy(invalid.image, "\\absolute.qcow2");
    assert(virtual_disk_open(&disk, controller, &invalid) == EFI_COMPROMISED_DATA);
    assert(disk.source == NULL);
}

static efi_status EFIAPI mock_install(efi_handle *handle, ...)
{
    *handle = controller;
    return EFI_SUCCESS;
}

static void test_io(void)
{
    efi_boot_services bs = {.install_multiple_protocol_interfaces = mock_install};
    virtual_disk disk = {0};
    uint8_t data[2048] = {0};
    const uint8_t zeroes[512] = {0};
    uint8_t buffer[512];

    write_be(data, 4, 0x514649fb);
    write_be(data + 4, 4, 2);
    write_be(data + 20, 4, 9);
    write_be(data + 24, 8, 512);
    write_be(data + 36, 4, 1);
    write_be(data + 40, 8, 1536);
    assert(cq_open(disk.layers, read_at, data, 512) != 0);
    write_be(data + 48, 8, 512);
    write_be(data + 56, 4, 1);
    write_be(data + 512, 8, 1024);
    for (size_t index = 0; index < 4; ++index) {
        write_be(data + 1024 + index * 2, 2, 1);
    }

    disk.bs = &bs;
    assert(cq_open(disk.layers, read_at, data, sizeof(data)) == 0);
    assert(virtual_disk_publish(&disk, driver) == EFI_SUCCESS);
    efi_block_io *block = &disk.block;
    uint32_t media = block->media->media_id;
    assert(block->media->media_present && block->media->read_only);
    assert(!block->media->logical_partition && !block->media->write_caching);
    assert(block->media->block_size == 512 && block->media->last_block == 0);
    assert(block->read_blocks(block, media + 1, 0, sizeof(buffer), buffer) == EFI_MEDIA_CHANGED);
    assert(block->read_blocks(block, media, 0, 511, buffer) == EFI_BAD_BUFFER_SIZE);
    assert(block->read_blocks(block, media, 1, sizeof(buffer), buffer) == EFI_INVALID_PARAMETER);
    assert(block->read_blocks(block, media, 0, sizeof(buffer), NULL) == EFI_INVALID_PARAMETER);
    memset(buffer, 0xaa, sizeof(buffer));
    assert(block->read_blocks(block, media, 0, sizeof(buffer), buffer) == EFI_SUCCESS);
    assert(memcmp(buffer, zeroes, sizeof(buffer)) == 0);
    assert(block->write_blocks(block, media, 0, sizeof(buffer), buffer) == EFI_WRITE_PROTECTED);
}

int main(void)
{
    test_io();
    test_unload();
    test_source_read();
    test_attach_rejects_invalid_paths();
    puts("virtual disk host tests passed");
    return 0;
}
