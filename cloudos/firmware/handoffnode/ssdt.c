#include "ssdt.h"
#include "record.h"

static const efi_guid acpi_table_protocol = {0xffe06bdd,0x6107,0x46a6,{0x7b,0xb2,0x5a,0x9c,0x7e,0xc5,0x27,0x5c}};

efi_status layer_acpi_install(efi_boot_services *services, layer_acpi_node *node, const void *esp_guid,
                              const void *volume_guid, const char *directory, const char *image)
{
    if (services == NULL || services->locate_protocol == NULL || node == NULL || node->protocol != NULL) {
        return EFI_INVALID_PARAMETER;
    }
    unsigned char record[CLOUD_HANDOFF_SIZE];
    if (!cloud_handoff_build(record, esp_guid, volume_guid, directory, image)) return EFI_INVALID_PARAMETER;
    uint8_t table[] = {
        'S','S','D','T', 78,0,0,0, 2,0, 'C','L','O','U','D','O', 'C','L','D','L','Y','R','0','1',
        1,0,0,0, 'C','L','O','S', 1,0,0,0,
        0x10,0x29,'\\','_','S','B','_', 0x5b,0x82,0x21,'C','L','D','S',
        0x08,'_','H','I','D',0x0d,'C','L','O','S','0','0','0','1',0,
        0x08,'_','U','I','D',0, 0x08,'_','S','T','A',0x0a,0x0f
    };
    _Static_assert(sizeof(table) == 78, "SSDT header and AML package lengths");
    uint8_t sum = 0;
    for (size_t index = 0; index < sizeof(table); ++index) sum += table[index];
    table[9] = (uint8_t)(0 - sum);
    void *interface = NULL;
    efi_status status = services->locate_protocol(&acpi_table_protocol, NULL, &interface);
    if (status != EFI_SUCCESS) return status;
    layer_acpi_protocol *protocol = interface;
    if (protocol == NULL || protocol->install == NULL || protocol->remove == NULL) return EFI_UNSUPPORTED;
    status = protocol->install(protocol, record, sizeof(record), &node->keys[0]);
    if (status != EFI_SUCCESS) return status;
    node->protocol = protocol;
    node->installed = 1;
    status = protocol->install(protocol, table, sizeof(table), &node->keys[1]);
    if (status == EFI_SUCCESS) node->installed = 2;
    return status;
}

efi_status layer_acpi_remove(layer_acpi_node *node)
{
    while (node->installed) {
        efi_status status = node->protocol->remove(node->protocol, node->keys[node->installed - 1]);
        if (status != EFI_SUCCESS) return status;
        --node->installed;
    }
    node->protocol = NULL;
    return EFI_SUCCESS;
}
