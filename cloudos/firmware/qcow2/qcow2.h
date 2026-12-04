#ifndef CLOUDOS_FIRMWARE_QCOW2_H
#define CLOUDOS_FIRMWARE_QCOW2_H

#include <stddef.h>
#include <stdint.h>

#define CQ_MAX_CHAIN_DEPTH 8

typedef int (*cq_read_at)(void *ctx, uint64_t offset, void *out, size_t len);

typedef struct cq_disk {
    uint64_t virtual_size;
    char backing_name[256];
    struct cq_disk *parent;

    cq_read_at fetch;
    void *ctx;
    uint64_t file_size;
    uint64_t l1_offset;
    uint64_t l1_bytes;
    uint64_t refcount_offset;
    uint64_t refcount_bytes;
    unsigned int cluster_bits;
    unsigned int version;
    unsigned int refcount_order;
} cq_disk;

int cq_open(cq_disk *disk, cq_read_at fetch, void *ctx, uint64_t file_size);
int cq_read(const cq_disk *disk, uint64_t offset, void *out, size_t len);

#endif
