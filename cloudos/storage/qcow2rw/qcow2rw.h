#ifndef CLOUDOS_STORAGE_QCOW2RW_H
#define CLOUDOS_STORAGE_QCOW2RW_H

#ifdef __cplusplus
extern "C" {
#endif

#include "../../firmware/qcow2/qcow2.h"

#define CQ_RW_SECTOR_SIZE 512u
#define CQ_RW_CLUSTER_SIZE 65536u

enum cq_rw_result {
    CQ_RW_OK = 0,
    CQ_RW_INVALID = -1,
    CQ_RW_IO = -2,
    CQ_RW_NO_SPACE = -3,
    CQ_RW_STOPPED = -4
};

typedef struct cq_rw_io {
    int (*write_at)(void *ctx, uint64_t offset, const void *data, size_t len);
    int (*extend)(void *ctx, uint64_t file_size);
    int (*flush)(void *ctx);
    uint64_t max_file_size;
} cq_rw_io;

typedef struct cq_rw {
    cq_disk leaf;
    cq_disk ancestors[2];
    cq_rw_io io;
    unsigned char *work;
    uint64_t next_free;
    int ready;
} cq_rw;

size_t cq_rw_workspace_size(uint64_t leaf_file_size);
int cq_rw_open(cq_rw *writer, const cq_disk *leaf, const cq_rw_io *io,
               void *workspace, size_t workspace_size);
int cq_rw_read(const cq_rw *writer, uint64_t offset, void *out, size_t len);
int cq_rw_write(cq_rw *writer, uint64_t offset, const void *data, size_t len);
int cq_rw_flush(cq_rw *writer);

#ifdef __cplusplus
}
#endif

#endif
