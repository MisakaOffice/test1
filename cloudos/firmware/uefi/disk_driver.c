#include "virtual_disk.h"

static efi_handle self;
static virtual_disk disk;

static efi_status EFIAPI attach(efi_handle source, const layer_config *config, efi_handle *controller)
{
    if (source == NULL || config == NULL || controller == NULL) {
        return EFI_INVALID_PARAMETER;
    }
    *controller = NULL;
    efi_status status = virtual_disk_open(&disk, source, config);
    if (status != EFI_SUCCESS) {
        return status;
    }
    status = virtual_disk_publish(&disk, self);
    if (status == EFI_SUCCESS) {
        *controller = disk.controller;
    }
    return status;
}

static layer_disk_control control = {.attach = attach};

static efi_status EFIAPI driver_unload(efi_handle image);
static efi_unload_image volatile unload_entry = driver_unload;

static efi_status EFIAPI driver_unload(efi_handle image)
{
    if (image != self || disk.in_read) {
        return EFI_ACCESS_DENIED;
    }
    efi_status status = virtual_disk_remove(&disk);
    if (status != EFI_SUCCESS) {
        return status;
    }
    return disk.bs->uninstall_multiple_protocol_interfaces(self, &layer_disk_control_guid, &control, (void *)NULL);
}

efi_status EFIAPI disk_driver_main(efi_handle image, efi_system_table *system)
{
    disk.bs = system->boot_services;
    self = image;
    void *interface = NULL;
    efi_status status = disk.bs->handle_protocol(image, &efi_loaded_image_guid, &interface);
    if (status != EFI_SUCCESS || interface == NULL) {
        return status != EFI_SUCCESS ? status : EFI_UNSUPPORTED;
    }
    efi_loaded_image *loaded = interface;
    loaded->unload = unload_entry;
    status = disk.bs->install_multiple_protocol_interfaces(&image, &layer_disk_control_guid, &control, (void *)NULL);
    if (status != EFI_SUCCESS) {
        loaded->unload = NULL;
    }
    return status;
}
