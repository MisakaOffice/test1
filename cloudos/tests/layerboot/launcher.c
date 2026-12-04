#include "probe_efi.h"

efi_status EFI_API efi_main(efi_handle own, system_table *system);
static efi_status (EFI_API *volatile own_entry)(efi_handle, system_table *) = efi_main;

efi_status EFI_API efi_main(efi_handle own, system_table *system)
{
    static const uint16_t loader_name[] = u"\\EFI\\CloudOS\\CloudOSLayer.efi";
    const uint8_t *source = NULL;
    void *interface = NULL;
    boot_services *boot = system->boot;
    if (own_entry != efi_main || boot->handle_protocol(own, &loaded_image_guid, &interface) != 0 || interface == NULL) {
        serial("\r\nCLOUDOS_LAYERBOOT_LAUNCHER_FAIL\r\n");
        qemu_exit(17);
    }
    const loaded_image *loaded = interface;
    if (boot->handle_protocol(loaded->device, &device_path_guid, &interface) == 0) {
        source = interface;
    }
    uint8_t path[512];
    size_t prefix = 0;
    const size_t bound = sizeof(path) - sizeof(loader_name) - 8;
    while (source != NULL && prefix + 4 <= bound && source[prefix] != 0x7f) {
        size_t node = source[prefix + 2] | ((size_t)source[prefix + 3] << 8);
        if (node < 4 || prefix + node > bound) {
            source = NULL;
            break;
        }
        prefix += node;
    }
    if (source == NULL || prefix + 4 > bound || prefix == 0 || source[prefix + 1] != 0xff || source[prefix + 2] != 4 || source[prefix + 3] != 0) {
        serial("\r\nCLOUDOS_LAYERBOOT_LAUNCHER_FAIL\r\n");
        qemu_exit(17);
    }
    for (size_t index = 0; index < prefix; index++) {
        path[index] = source[index];
    }
    path[prefix++] = 4;
    path[prefix++] = 4;
    path[prefix++] = sizeof(loader_name) + 4;
    path[prefix++] = 0;
    for (size_t index = 0; index < sizeof(loader_name) / sizeof(loader_name[0]); index++) {
        path[prefix++] = (uint8_t)loader_name[index];
        path[prefix++] = (uint8_t)(loader_name[index] >> 8);
    }
    path[prefix++] = 0x7f;
    path[prefix++] = 0xff;
    path[prefix++] = 4;
    path[prefix] = 0;
    efi_handle loader = NULL;
    efi_status status = boot->load_image(0, own, path, NULL, 0, &loader);
    if (status != 0 || loader == NULL) {
        serial_status("\r\nCLOUDOS_LAYERBOOT_LAUNCHER_FAIL:load:", status);
        qemu_exit(17);
    }
    size_t size = 0;
    uint16_t *data = NULL;
    status = boot->start_image(loader, &size, &data);
    serial_status(status == 0 ? "\r\nCLOUDOS_LAYERBOOT_LAUNCHER_FAIL:returned:" : "\r\nCLOUDOS_LAYERBOOT_LOADER_REJECTED:", status);
    qemu_exit(17);
}
