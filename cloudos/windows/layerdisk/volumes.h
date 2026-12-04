#ifndef CLOUDOS_LAYERDISK_VOLUMES_H
#define CLOUDOS_LAYERDISK_VOLUMES_H

#include <ntifs.h>

#define LD_POOL_TAG 'DsLC'

NTSTATUS ld_open_volume(const GUID *partition, const BOOTDISK_INFORMATION_EX *boot,
                       BOOLEAN esp, HANDLE *root, ULONGLONG *capacity);
NTSTATUS ld_open_component(HANDLE directory, const char *name, size_t length,
                          BOOLEAN is_directory, BOOLEAN writable, HANDLE *handle);

#endif
