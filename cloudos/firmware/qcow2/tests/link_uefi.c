#include "qcow2.h"

static cq_disk disk;
static unsigned char byte;

static int fail_read(void *ctx, uint64_t offset, void *out, size_t len)
{
    (void)ctx;
    (void)offset;
    (void)out;
    (void)len;
    return -1;
}

size_t efi_main(void *image, void *system_table)
{
    (void)image;
    (void)system_table;
    return (size_t)(cq_open(&disk, fail_read, NULL, 0) + cq_read(&disk, 0, &byte, 1));
}
