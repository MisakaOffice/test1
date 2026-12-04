#include "scsi.h"

#include <assert.h>
#include <stdio.h>
#include <string.h>

typedef struct {
    ld_backend_result fault;
    ld_backend_result flush_fault;
    uint64_t offset;
    size_t length;
    unsigned reads;
    unsigned writes;
    unsigned flushes;
    uint8_t first_written;
    int unavailable;
} disk_probe;

static ld_backend_result read_probe(void *context, uint64_t offset, void *data, size_t length)
{
    disk_probe *probe = context;
    ++probe->reads;
    probe->offset = offset;
    probe->length = length;
    if (probe->fault == LD_IO_OK) {
        memset(data, 0x5a, length);
    }
    return probe->fault;
}

static ld_backend_result write_probe(void *context, uint64_t offset, const void *data, size_t length)
{
    disk_probe *probe = context;
    ++probe->writes;
    probe->offset = offset;
    probe->length = length;
    probe->first_written = *(const uint8_t *)data;
    return probe->fault;
}

static ld_backend_result flush_probe(void *context)
{
    disk_probe *probe = context;
    ++probe->flushes;
    return probe->flush_fault;
}

static int available_probe(void *context)
{
    return !((disk_probe *)context)->unavailable;
}

static ld_scsi_disk create_disk(disk_probe *probe, uint64_t blocks)
{
    ld_scsi_disk disk = {0};
    uint8_t partition[16] = {0x12, 0x34};
    disk.blocks = blocks;
    disk.context = probe;
    disk.read = read_probe;
    disk.write = write_probe;
    disk.flush = flush_probe;
    disk.available = available_probe;
    ld_scsi_set_id(&disk, partition, 0x42);
    return disk;
}

static void test_inquiry_and_luns(void)
{
    disk_probe probe = {0};
    ld_scsi_disk disk = create_disk(&probe, 4);
    uint8_t data[128];
    uint8_t inquiry[6] = {0x12, 0, 0, 0, 4};
    memset(data, 0xee, sizeof(data));
    ld_scsi_result result = ld_scsi_execute(&disk, inquiry, sizeof(inquiry), LD_DATA_IN, data, sizeof(data));
    assert(result.status == LD_GOOD && result.transferred == 4 && data[0] == 0 && data[4] == 0xee);
    inquiry[4] = 96;
    result = ld_scsi_execute(&disk, inquiry, sizeof(inquiry), LD_DATA_IN, data, sizeof(data));
    assert(result.transferred == 36 && data[4] == 31 && memcmp(data + 8, "CLOUDOS ", 8) == 0);
    inquiry[1] = 1;
    result = ld_scsi_execute(&disk, inquiry, sizeof(inquiry), LD_DATA_IN, data, sizeof(data));
    assert(result.status == LD_GOOD && result.transferred == 8 && data[3] == 4 && data[7] == 0xb0);
    inquiry[2] = 0x80;
    result = ld_scsi_execute(&disk, inquiry, sizeof(inquiry), LD_DATA_IN, data, sizeof(data));
    assert(result.transferred == 52 && memcmp(data + 4, "1234", 4) == 0 && memcmp(data + 50, "42", 2) == 0);
    inquiry[2] = 0x83;
    result = ld_scsi_execute(&disk, inquiry, sizeof(inquiry), LD_DATA_IN, data, sizeof(data));
    assert(result.transferred == 64 && data[4] == 2 && data[5] == 1 && data[7] == 56);
    assert(memcmp(data + 8, "CLOUDOS ", 8) == 0 && memcmp(data + 16, "1234", 4) == 0);
    inquiry[2] = 0xb0;
    result = ld_scsi_execute(&disk, inquiry, sizeof(inquiry), LD_DATA_IN, data, sizeof(data));
    assert(result.transferred == 64 && data[3] == 60 && data[11] == LD_MAX_TRANSFER / LD_BLOCK_SIZE);
    inquiry[2] = 0xb2;
    result = ld_scsi_execute(&disk, inquiry, sizeof(inquiry), LD_DATA_IN, data, sizeof(data));
    assert(result.status == LD_CHECK && result.sense.key == 5 && result.sense.asc == 0x24);

    uint8_t luns[12] = {0xa0, 0, 0, 0, 0, 0, 0, 0, 0, 16};
    result = ld_scsi_execute(&disk, luns, sizeof(luns), LD_DATA_IN, data, sizeof(data));
    assert(result.status == LD_GOOD && result.transferred == 16 && data[3] == 8 && data[8] == 0);
    luns[9] = 8;
    result = ld_scsi_execute(&disk, luns, sizeof(luns), LD_DATA_IN, data, sizeof(data));
    assert(result.status == LD_CHECK && result.sense.asc == 0x24);
}

static void test_capacity_and_mode(void)
{
    disk_probe probe = {0};
    ld_scsi_disk disk = create_disk(&probe, UINT64_C(0x100000010));
    uint8_t data[64];
    uint8_t short_capacity[10] = {0x25};
    static const uint8_t last32[] = {0xff, 0xff, 0xff, 0xff, 0, 0, 2, 0};
    ld_scsi_result result = ld_scsi_execute(&disk, short_capacity, sizeof(short_capacity), LD_DATA_IN, data, sizeof(data));
    assert(result.transferred == 8 && memcmp(data, last32, sizeof(last32)) == 0);
    result = ld_scsi_execute(&disk, short_capacity, sizeof(short_capacity), LD_DATA_IN, data, 4);
    assert(result.status == LD_OVERRUN && result.transferred == 0);
    uint8_t capacity[16] = {0x9e, 0x10, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 32};
    static const uint8_t last64[] = {0, 0, 0, 1, 0, 0, 0, 0x0f, 0, 0, 2, 0};
    result = ld_scsi_execute(&disk, capacity, sizeof(capacity), LD_DATA_IN, data, sizeof(data));
    assert(result.transferred == 32 && memcmp(data, last64, sizeof(last64)) == 0 && data[14] == 0);
    capacity[1] = 0x11;
    result = ld_scsi_execute(&disk, capacity, sizeof(capacity), LD_DATA_IN, data, sizeof(data));
    assert(result.status == LD_CHECK && result.sense.asc == 0x24);

    uint8_t mode6[6] = {0x1a, 8, 0x3f, 0, 255};
    result = ld_scsi_execute(&disk, mode6, sizeof(mode6), LD_DATA_IN, data, sizeof(data));
    assert(result.transferred == 24 && data[0] == 23 && data[2] == 0x10 && data[3] == 0);
    assert(data[4] == 8 && data[5] == 18 && (data[6] & 4) == 0);
    uint8_t mode10[10] = {0x5a, 0x10, 8, 0, 0, 0, 0, 0, 64};
    result = ld_scsi_execute(&disk, mode10, sizeof(mode10), LD_DATA_IN, data, sizeof(data));
    assert(result.transferred == 44 && data[1] == 42 && data[4] == 1 && data[7] == 16 && data[24] == 8);
    mode6[2] = 0xc8;
    result = ld_scsi_execute(&disk, mode6, sizeof(mode6), LD_DATA_IN, data, sizeof(data));
    assert(result.status == LD_CHECK && result.sense.asc == 0x39);
}

static void test_read_write_and_flush(void)
{
    disk_probe probe = {0};
    ld_scsi_disk disk = create_disk(&probe, UINT64_C(0x100000010));
    uint8_t data[LD_BLOCK_SIZE * 2];
    uint8_t read10[10] = {0x28, 0, 0, 0, 0, 7, 0, 0, 2};
    ld_scsi_result result = ld_scsi_execute(&disk, read10, sizeof(read10), LD_DATA_IN, data, sizeof(data));
    assert(result.status == LD_GOOD && result.transferred == sizeof(data));
    assert(probe.reads == 1 && probe.offset == 7 * LD_BLOCK_SIZE && data[1023] == 0x5a);
    result = ld_scsi_execute(&disk, read10, sizeof(read10), LD_DATA_IN, data, sizeof(data) - 1);
    assert(result.status == LD_OVERRUN && result.transferred == 0 && probe.reads == 1);
    result = ld_scsi_execute(&disk, read10, 6, LD_DATA_IN, data, sizeof(data));
    assert(result.status == LD_CHECK && result.sense.asc == 0x24 && probe.reads == 1);
    result = ld_scsi_execute(&disk, read10, sizeof(read10), LD_DATA_OUT, data, sizeof(data));
    assert(result.status == LD_CHECK && probe.reads == 1);

    uint8_t write16[16] = {0x8a, 8, 0, 0, 0, 1, 0, 0, 0, 0x0f, 0, 0, 0, 1};
    data[0] = 0x99;
    result = ld_scsi_execute(&disk, write16, sizeof(write16), LD_DATA_OUT, data, LD_BLOCK_SIZE);
    assert(result.status == LD_GOOD && result.transferred == LD_BLOCK_SIZE);
    assert(probe.offset == UINT64_C(0x10000000f) * LD_BLOCK_SIZE && probe.first_written == 0x99);
    assert(probe.writes == 1 && probe.flushes == 1);
    write16[13] = 2;
    result = ld_scsi_execute(&disk, write16, sizeof(write16), LD_DATA_OUT, data, sizeof(data));
    assert(result.status == LD_CHECK && result.sense.asc == 0x21 && probe.writes == 1);
    write16[13] = 0;
    result = ld_scsi_execute(&disk, write16, sizeof(write16), LD_NO_DATA, NULL, 0);
    assert(result.status == LD_GOOD && result.transferred == 0 && probe.writes == 1);

    uint8_t write10[10] = {0x2a, 0, 0, 0, 0, 9, 0, 0, 1};
    probe.flush_fault = LD_IO_ERROR;
    result = ld_scsi_execute(&disk, write10, sizeof(write10), LD_DATA_OUT, data, LD_BLOCK_SIZE);
    assert(result.status == LD_CHECK && result.transferred == 0 && result.sense.asc == 0x44);
    assert(probe.writes == 2 && probe.flushes == 2);
    probe.flush_fault = LD_IO_OK;
    uint8_t read16[16] = {0x88, 0x10, 0, 0, 0, 1, 0, 0, 0, 0x0e, 0, 0, 0, 2};
    result = ld_scsi_execute(&disk, read16, sizeof(read16), LD_DATA_IN, data, sizeof(data));
    assert(result.transferred == sizeof(data) && probe.offset == UINT64_C(0x10000000e) * LD_BLOCK_SIZE);
    read16[5] = 0;
    read16[9] = 0;
    read16[13] = (uint8_t)(LD_MAX_TRANSFER / LD_BLOCK_SIZE + 1);
    result = ld_scsi_execute(&disk, read16, sizeof(read16), LD_DATA_IN, data, sizeof(data));
    assert(result.status == LD_CHECK && result.sense.asc == 0x24);

    uint8_t sync10[10] = {0x35};
    uint8_t sync16[16] = {0x91};
    assert(ld_scsi_execute(&disk, sync10, sizeof(sync10), LD_NO_DATA, NULL, 0).status == LD_GOOD);
    assert(ld_scsi_execute(&disk, sync16, sizeof(sync16), LD_NO_DATA, NULL, 0).status == LD_GOOD);
    assert(ld_scsi_flush(&disk).status == LD_GOOD && probe.flushes == 5);
    sync10[1] = 2;
    assert(ld_scsi_execute(&disk, sync10, sizeof(sync10), LD_NO_DATA, NULL, 0).status == LD_CHECK);
    assert(probe.flushes == 5);
}

static void test_sense_and_start_stop(void)
{
    disk_probe probe = {0};
    ld_scsi_disk disk = create_disk(&probe, 4);
    uint8_t data[LD_BLOCK_SIZE];
    uint8_t tur[6] = {0};
    assert(ld_scsi_execute(&disk, tur, sizeof(tur), LD_NO_DATA, NULL, 0).status == LD_GOOD);
    uint8_t bad[6] = {0xff};
    ld_scsi_result result = ld_scsi_execute(&disk, bad, sizeof(bad), LD_NO_DATA, NULL, 0);
    assert(result.status == LD_CHECK && result.sense.key == 5 && result.sense.asc == 0x20);
    uint8_t sense[6] = {3, 0, 0, 0, LD_SENSE_SIZE};
    result = ld_scsi_execute(&disk, sense, sizeof(sense), LD_DATA_IN, data, sizeof(data));
    assert(result.transferred == LD_SENSE_SIZE && data[0] == 0x70 && data[2] == 5 && data[12] == 0x20);
    result = ld_scsi_execute(&disk, sense, sizeof(sense), LD_DATA_IN, data, sizeof(data));
    assert(result.transferred == LD_SENSE_SIZE && data[2] == 0 && data[12] == 0);

    uint8_t read10[10] = {0x28, 0, 0, 0, 0, 0, 0, 0, 1};
    probe.fault = LD_IO_ERROR;
    result = ld_scsi_execute(&disk, read10, sizeof(read10), LD_DATA_IN, data, sizeof(data));
    assert(result.status == LD_CHECK && result.sense.key == 3 && result.sense.asc == 0x11);
    read10[0] = 0x2a;
    probe.fault = LD_IO_FULL;
    result = ld_scsi_execute(&disk, read10, sizeof(read10), LD_DATA_OUT, data, sizeof(data));
    assert(result.status == LD_CHECK && result.sense.key == 7 && result.sense.asc == 0x27 && result.sense.ascq == 7);
    probe.fault = LD_IO_STOPPED;
    result = ld_scsi_execute(&disk, read10, sizeof(read10), LD_DATA_OUT, data, sizeof(data));
    assert(result.status == LD_CHECK && result.sense.key == 2 && result.sense.asc == 0x04);
    uint8_t verify[10] = {0x2f, 0, 0, 0, 0, 0, 0, 0, 2};
    probe.fault = LD_IO_OK;
    assert(ld_scsi_execute(&disk, verify, sizeof(verify), LD_NO_DATA, NULL, 0).status == LD_GOOD);
    assert(probe.reads == 3);
    verify[1] = 2;
    assert(ld_scsi_execute(&disk, verify, sizeof(verify), LD_NO_DATA, NULL, 0).status == LD_CHECK);

    uint8_t start_stop[6] = {0x1b};
    assert(ld_scsi_execute(&disk, start_stop, sizeof(start_stop), LD_NO_DATA, NULL, 0).status == LD_GOOD);
    result = ld_scsi_execute(&disk, tur, sizeof(tur), LD_NO_DATA, NULL, 0);
    assert(result.status == LD_CHECK && result.sense.key == 2 && result.sense.ascq == 2);
    start_stop[4] = 1;
    assert(ld_scsi_execute(&disk, start_stop, sizeof(start_stop), LD_NO_DATA, NULL, 0).status == LD_GOOD);
    assert(ld_scsi_execute(&disk, tur, sizeof(tur), LD_NO_DATA, NULL, 0).status == LD_GOOD);
    assert(probe.flushes == 1);
    start_stop[4] = 2;
    assert(ld_scsi_execute(&disk, start_stop, sizeof(start_stop), LD_NO_DATA, NULL, 0).status == LD_CHECK);

    probe.unavailable = 1;
    result = ld_scsi_execute(&disk, tur, sizeof(tur), LD_NO_DATA, NULL, 0);
    assert(result.status == LD_CHECK && result.sense.key == 2 && result.sense.asc == 4);
    read10[0] = 0x28;
    assert(ld_scsi_execute(&disk, read10, sizeof(read10), LD_DATA_IN, data, sizeof(data)).status == LD_CHECK);
    assert(probe.reads == 3);
    assert(ld_scsi_execute(&disk, sense, sizeof(sense), LD_DATA_IN, data, sizeof(data)).status == LD_GOOD);
    assert(data[2] == 2 && data[12] == 4);
}

int main(void)
{
    test_inquiry_and_luns();
    test_capacity_and_mode();
    test_read_write_and_flush();
    test_sense_and_start_stop();
    puts("layerdisk SCSI: 4 suites passed");
    return 0;
}
