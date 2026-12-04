#include "qcow2.h"

#include <limits.h>
#include <stdio.h>
#include <string.h>

#define CLUSTER_SIZE 65536u
#define IMAGE_SIZE (4 * CLUSTER_SIZE)

static int fetch_file(void *ctx, uint64_t offset, void *out, size_t len)
{
    FILE *file = ctx;

    if (offset > LONG_MAX || fseek(file, (long)offset, SEEK_SET) != 0) {
        return -1;
    }
    return fread(out, 1, len, file) == len ? 0 : -1;
}

static int open_file(cq_disk *disk, FILE *file)
{
    long length;

    if (file == NULL || fseek(file, 0, SEEK_END) != 0 || (length = ftell(file)) < 0) {
        return -1;
    }
    return cq_open(disk, fetch_file, file, (uint64_t)length);
}

static int check_fixture(FILE *base_file, FILE *child_file)
{
    static unsigned char bytes[IMAGE_SIZE];
    static const unsigned char expected[] = {0x41, 0, 0x62, 0x41};
    cq_disk base, child;

    if (open_file(&base, base_file) != 0 || open_file(&child, child_file) != 0 ||
        child.virtual_size != sizeof(bytes) || strcmp(child.backing_name, "base.qcow2") != 0) {
        fputs("cannot open the generated v2/v3 chain\n", stderr);
        return 1;
    }
    child.parent = &base;
    if (cq_read(&child, 0, bytes, sizeof(bytes)) != 0) {
        fputs("cannot read the generated v2/v3 chain\n", stderr);
        return 1;
    }
    for (size_t index = 0; index < sizeof(bytes); ++index) {
        if (bytes[index] != expected[index / CLUSTER_SIZE]) {
            fprintf(stderr, "unexpected byte in generated chain at %zu\n", index);
            return 1;
        }
    }
    puts("generated v2/v3 qcow2 chain passed: parent/zero/child/parent across 256 KiB");
    return 0;
}

int main(int argc, char **argv)
{
    FILE *base_file, *child_file;
    int result;

    if (argc != 3) {
        fputs("usage: read_generated_chain <base.qcow2> <child.qcow2>\n", stderr);
        return 1;
    }
    base_file = fopen(argv[1], "rb");
    child_file = fopen(argv[2], "rb");
    result = check_fixture(base_file, child_file);
    if (child_file != NULL) {
        fclose(child_file);
    }
    if (base_file != NULL) {
        fclose(base_file);
    }
    return result;
}
