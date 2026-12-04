#ifndef CLOUDOS_EFI_SUPPORT_H
#define CLOUDOS_EFI_SUPPORT_H

#include "efi.h"
#include "layerboot.h"

const uint8_t *efi_get_path(efi_boot_services *bs, efi_handle handle, size_t *size);
efi_status efi_open_root(efi_boot_services *bs, efi_handle handle, efi_file **root);
efi_status efi_close_file(efi_file *file, efi_status status);
void efi_widen(uint16_t *out, const char *ascii);
efi_status efi_get_info(efi_file *file, efi_file_info *info);
efi_status efi_read_exact(efi_file *file, void *buffer, size_t size);
efi_status efi_expect_eof(efi_file *file);
bool efi_logical_partition(efi_boot_services *bs, efi_handle handle);
efi_status efi_require_gpt_data(efi_boot_services *bs, efi_handle handle, const uint8_t guid[16]);
efi_status efi_find_source(efi_boot_services *bs, efi_handle esp, const uint8_t guid[16], efi_handle *source);

#endif
