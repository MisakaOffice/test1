#ifndef CLOUDOS_HANDOFF_SSDT_H
#define CLOUDOS_HANDOFF_SSDT_H

#include "../uefi/efi.h"

typedef struct layer_acpi_protocol layer_acpi_protocol;

struct layer_acpi_protocol {
    efi_status (EFIAPI *install)(layer_acpi_protocol *, void *, size_t, size_t *);
    efi_status (EFIAPI *remove)(layer_acpi_protocol *, size_t);
};

typedef struct {
    layer_acpi_protocol *protocol;
    size_t keys[2];
    unsigned installed;
} layer_acpi_node;

efi_status layer_acpi_install(efi_boot_services *services, layer_acpi_node *node, const void *esp_guid,
                              const void *volume_guid, const char *directory, const char *image);
efi_status layer_acpi_remove(layer_acpi_node *node);

#endif
