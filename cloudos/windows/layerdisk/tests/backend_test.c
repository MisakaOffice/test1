#define _FILE_OFFSET_BITS 64
#include "backend.h"

#include <assert.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#ifdef _WIN32
#define seek_to _fseeki64
#define position _ftelli64
#else
#define seek_to fseek
#define position ftell
#endif

static int fetch(void *context, uint64_t offset, void *out, size_t length)
{
    FILE *file = context;
    return seek_to(file, offset, SEEK_SET) != 0 || fread(out, 1, length, file) != length;
}

static int store(void *context, uint64_t offset, const void *data, size_t length)
{
    FILE *file = context;
    return seek_to(file, offset, SEEK_SET) != 0 || fwrite(data, 1, length, file) != length;
}

static int extend(void *context, uint64_t length)
{
    const uint8_t zero = 0;
    return store(context, length - 1, &zero, 1);
}

static int flush_file(void *context)
{
    return fflush(context);
}

static void open_image(cq_disk *disk, FILE *file)
{
    assert(file != NULL && seek_to(file, 0, SEEK_END) == 0);
    assert(cq_open(disk, fetch, file, (uint64_t)position(file)) == 0);
}

int main(int argc, char **argv)
{
    assert(argc == 4);
    FILE *base_file = fopen(argv[1], "rb");
    FILE *middle_file = fopen(argv[2], "rb");
    FILE *leaf_file = fopen(argv[3], "r+b");
    cq_disk base;
    cq_disk middle;
    cq_disk leaf;
    open_image(&base, base_file);
    open_image(&middle, middle_file);
    open_image(&leaf, leaf_file);
    assert(strcmp(leaf.backing_name, "middle.qcow2") == 0 && strcmp(middle.backing_name, "base.qcow2") == 0);
    leaf.parent = &middle;
    middle.parent = &base;

    uint8_t partition[16] = {0xab};
    ld_scsi_disk disk = {0};
    cq_rw writer;
    cq_rw_io io = {store, extend, flush_file, 32 * 1024 * 1024};
    size_t workspace_size = cq_rw_workspace_size(leaf.file_size);
    void *workspace = malloc(workspace_size);
    assert(workspace != NULL);
    assert(ld_attach_qcow2(&disk, &writer, &leaf, &io, workspace, workspace_size, partition, 1) == CQ_RW_OK);
    assert(disk.blocks == leaf.virtual_size / LD_BLOCK_SIZE);

    uint8_t data[2 * LD_BLOCK_SIZE];
    uint8_t read[16] = {0x88, 0, 0, 0, 0, 0, 0, 0, 0, 127, 0, 0, 0, 2};
    uint8_t write[10] = {0x2a, 8, 0, 0, 0, 127, 0, 0, 2};
    assert(ld_scsi_execute(&disk, read, sizeof(read), LD_DATA_IN, data, sizeof(data)).transferred == sizeof(data));
    for (size_t index = 0; index < sizeof(data); ++index) {
        assert(data[index] == 0x41);
    }
    memset(data, 0x6d, sizeof(data));
    assert(ld_scsi_execute(&disk, write, sizeof(write), LD_DATA_OUT, data, sizeof(data)).transferred == sizeof(data));
    assert(ld_scsi_flush(&disk).status == LD_GOOD);
    memset(data, 0, sizeof(data));
    assert(ld_scsi_execute(&disk, read, sizeof(read), LD_DATA_IN, data, sizeof(data)).transferred == sizeof(data));
    assert(data[0] == 0x6d && data[sizeof(data) - 1] == 0x6d);
    assert(fclose(leaf_file) == 0);
    leaf_file = fopen(argv[3], "rb");
    open_image(&leaf, leaf_file);
    leaf.parent = &middle;
    uint8_t reopened[4 * LD_BLOCK_SIZE];
    assert(cq_read(&leaf, 126 * LD_BLOCK_SIZE, reopened, sizeof(reopened)) == 0);
    for (size_t index = 0; index < sizeof(reopened); ++index) {
        assert(reopened[index] == (index < LD_BLOCK_SIZE || index >= 3 * LD_BLOCK_SIZE ? 0x41 : 0x6d));
    }
    assert(cq_read(&middle, 127 * LD_BLOCK_SIZE, data, sizeof(data)) == 0);
    assert(data[0] == 0x41 && data[sizeof(data) - 1] == 0x41);
    assert(fclose(leaf_file) == 0 && fclose(middle_file) == 0 && fclose(base_file) == 0);
    free(workspace);
    puts("layerdisk QCOW2: SCSI cross-cluster read/write/flush and reopen passed");
    return 0;
}
