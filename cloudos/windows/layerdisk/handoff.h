#ifndef CLOUDOS_LAYERDISK_HANDOFF_H
#define CLOUDOS_LAYERDISK_HANDOFF_H

#include "backend.h"
#include "volumes.h"

typedef struct {
    HANDLE handle;
    ULONGLONG size;
    ULONGLONG id;
} ld_image_file;

typedef struct {
    cq_rw writer;
    void *workspace;
    ld_image_file files[CQ_MAX_CHAIN_DEPTH];
    cq_disk layers[CQ_MAX_CHAIN_DEPTH];
} ld_media;

NTSTATUS ld_read_settings(PDRIVER_OBJECT driver, GUID *esp);
NTSTATUS ld_open_media(ld_media *media, ld_scsi_disk *disk, const GUID *esp, const BOOTDISK_INFORMATION_EX *boot);
void ld_close_media(ld_media *media);

#endif
