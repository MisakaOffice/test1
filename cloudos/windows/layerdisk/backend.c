#include "backend.h"

_Static_assert(LD_BLOCK_SIZE == CQ_RW_SECTOR_SIZE, "QCOW2 writer sector size");

static ld_backend_result translate(int status)
{
    switch (status) {
    case CQ_RW_OK: return LD_IO_OK;
    case CQ_RW_NO_SPACE: return LD_IO_FULL;
    case CQ_RW_STOPPED: return LD_IO_STOPPED;
    default: return LD_IO_ERROR;
    }
}

static ld_backend_result read_image(void *context, uint64_t offset, void *out, size_t length)
{
    return translate(cq_rw_read(context, offset, out, length));
}

static ld_backend_result write_image(void *context, uint64_t offset, const void *data, size_t length)
{
    return translate(cq_rw_write(context, offset, data, length));
}

static ld_backend_result flush_image(void *context)
{
    return translate(cq_rw_flush(context));
}

static int available(void *context)
{
    return ((const cq_rw *)context)->ready;
}

int ld_attach_qcow2(ld_scsi_disk *disk, cq_rw *writer, const cq_disk *leaf, const cq_rw_io *io,
                    void *workspace, size_t workspace_size, const uint8_t partition[16], uint64_t file_id)
{
    if (leaf->virtual_size == 0 || leaf->virtual_size % LD_BLOCK_SIZE != 0) {
        return CQ_RW_INVALID;
    }
    int status = cq_rw_open(writer, leaf, io, workspace, workspace_size);
    if (status != CQ_RW_OK) {
        return status;
    }
    ld_scsi_set_id(disk, partition, file_id);
    disk->context = writer;
    disk->read = read_image;
    disk->write = write_image;
    disk->flush = flush_image;
    disk->available = available;
    disk->blocks = leaf->virtual_size / LD_BLOCK_SIZE;
    return CQ_RW_OK;
}
