#ifndef CLOUDOS_LAYERDISK_BACKEND_H
#define CLOUDOS_LAYERDISK_BACKEND_H

#include "../../storage/qcow2rw/qcow2rw.h"
#include "scsi.h"

int ld_attach_qcow2(ld_scsi_disk *disk, cq_rw *writer, const cq_disk *leaf, const cq_rw_io *io,
                    void *workspace, size_t workspace_size, const uint8_t partition[16], uint64_t file_id);

#endif
