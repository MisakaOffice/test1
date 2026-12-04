#include "probe_efi.h"
#include "probe_acpi.h"

#ifndef PROBE_NONCE
#error A fresh per-run probe nonce is required
#endif

efi_status EFI_API efi_main(efi_handle own, system_table *system);
static efi_status (EFI_API *volatile own_entry)(efi_handle, system_table *) = efi_main;
static const efi_guid block_io_guid = {{0x21, 0x5b, 0x4e, 0x96, 0x59, 0x64, 0xd2, 0x11, 0x8e, 0x39, 0x00, 0xa0, 0xc9, 0x69, 0x72, 0x3b}};
static const efi_guid child_partition_guid = {{0xfe, 0xdc, 0xba, 0x98, 0x76, 0x54, 0x32, 0x10, 8, 7, 6, 5, 4, 3, 2, 1}};

static efi_status failed(const char *reason)
{
    serial("\r\nCLOUDOS_LAYERBOOT_PROBE_FAIL:");
    serial(reason);
    serial("\r\n");
    return EFI_ERROR(33);
}

efi_status EFI_API efi_main(efi_handle own, system_table *system)
{
    static const char markers[][36] = {"L0:" PROBE_NONCE, "L1:" PROBE_NONCE, "L2:" PROBE_NONCE};
    static const char *const names[] = {"base", "middle", "top"};
    boot_services *boot = system->boot;
    void *interface = NULL;
    if (own_entry != efi_main || boot->handle_protocol(own, &loaded_image_guid, &interface) != 0 || interface == NULL) {
        return failed("loaded-image");
    }
    if (!probe_layer_acpi(system)) return failed("acpi-enumeration");
    efi_handle child = ((const loaded_image *)interface)->device;
    if (boot->handle_protocol(child, &device_path_guid, &interface) != 0 || interface == NULL) {
        return failed("device-path");
    }
    const uint8_t *child_path = interface;
    size_t offset = 0;
    if (child_path[0] != 1 || child_path[1] != 4 || child_path[3] != 0 || child_path[2] < 20) {
        return failed("not-virtual");
    }
    offset = child_path[2];
    const uint8_t *hd = child_path + offset;
    if (hd[0] != 4 || hd[1] != 1 || hd[2] != 42 || hd[3] != 0 || hd[40] != 2 || hd[41] != 2 ||
        !equal_bytes(hd + 24, child_partition_guid.bytes, sizeof(child_partition_guid.bytes)) ||
        hd[42] != 0x7f || hd[43] != 0xff || hd[44] != 4 || hd[45] != 0) {
        return failed("child-partition");
    }
    const uint8_t *remainder = child_path;
    efi_handle parent = NULL;
    if (boot->locate_device_path(&block_io_guid, &remainder, &parent) != 0 || parent != child ||
        boot->handle_protocol(child, &block_io_guid, &interface) != 0 || interface == NULL) {
        return failed("block-io");
    }
    block_io *block = interface;
    block_media *media = block->media;
    if (media == NULL || !media->present || !media->partition || !media->read_only || media->block_size != 512 || media->last_block < 257) {
        return failed("read-only-media");
    }
    _Alignas(64) uint8_t sector[512];
    for (size_t index = 0; index < 3; index++) {
        if (block->read(block, media->id, 1 + 128 * index, sizeof(sector), sector) != 0) {
            return failed("read");
        }
        if (!equal_bytes(sector, markers[index], sizeof(markers[index]))) {
            return failed(names[index]);
        }
    }
    if (block->write(block, media->id, 257, sizeof(sector), sector) != EFI_ERROR(8)) {
        return failed("write-protection");
    }
    serial("\r\nCLOUDOS_LAYERBOOT_OK:" PROBE_NONCE "\r\n");
    qemu_exit(16);
}
