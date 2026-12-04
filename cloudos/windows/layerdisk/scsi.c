#include "scsi.h"

#include <stdbool.h>

enum {
    TEST_UNIT_READY = 0x00,
    REQUEST_SENSE = 0x03,
    INQUIRY = 0x12,
    MODE_SENSE_6 = 0x1a,
    START_STOP_UNIT = 0x1b,
    PREVENT_ALLOW = 0x1e,
    READ_CAPACITY_10 = 0x25,
    READ_10 = 0x28,
    WRITE_10 = 0x2a,
    VERIFY_10 = 0x2f,
    SYNC_CACHE_10 = 0x35,
    MODE_SENSE_10 = 0x5a,
    READ_16 = 0x88,
    WRITE_16 = 0x8a,
    VERIFY_16 = 0x8f,
    SYNC_CACHE_16 = 0x91,
    SERVICE_ACTION_IN_16 = 0x9e,
    REPORT_LUNS = 0xa0
};

static uint64_t get_be(const uint8_t *bytes, size_t length)
{
    uint64_t value = 0;
    for (size_t index = 0; index < length; ++index) {
        value = value << 8 | bytes[index];
    }
    return value;
}

static void put_be(uint8_t *bytes, size_t length, uint64_t value)
{
    while (length != 0) {
        bytes[--length] = (uint8_t)value;
        value >>= 8;
    }
}

static void copy_bytes(uint8_t *out, const uint8_t *in, size_t length)
{
    for (size_t index = 0; index < length; ++index) {
        out[index] = in[index];
    }
}

static bool is_zero(const uint8_t *bytes, size_t length)
{
    for (size_t index = 0; index < length; ++index) {
        if (bytes[index] != 0) {
            return false;
        }
    }
    return true;
}

void ld_scsi_set_id(ld_scsi_disk *disk, const uint8_t partition[16], uint64_t file_id)
{
    static const uint8_t hex[] = "0123456789ABCDEF";
    uint8_t id[24];
    copy_bytes(id, partition, 16);
    put_be(id + 16, 8, file_id);
    for (size_t index = 0; index < sizeof(id); ++index) {
        disk->serial[2 * index] = hex[id[index] >> 4];
        disk->serial[2 * index + 1] = hex[id[index] & 15];
    }
}

void ld_scsi_encode_sense(ld_sense sense, uint8_t data[LD_SENSE_SIZE])
{
    const uint8_t fixed[LD_SENSE_SIZE] = {0x70, 0, sense.key, 0, 0, 0, 0, 10, 0, 0, 0, 0,
                                          sense.asc, sense.ascq};
    copy_bytes(data, fixed, sizeof(fixed));
}

static ld_scsi_result good(size_t transferred)
{
    return (ld_scsi_result){.status = LD_GOOD, .transferred = transferred};
}

static ld_scsi_result check(ld_scsi_disk *disk, uint8_t key, uint8_t asc, uint8_t ascq)
{
    disk->pending_sense = (ld_sense){key, asc, ascq};
    return (ld_scsi_result){.status = LD_CHECK, .sense = disk->pending_sense};
}

static ld_scsi_result bad_field(ld_scsi_disk *disk)
{
    return check(disk, 0x05, 0x24, 0);
}

static ld_scsi_result response(ld_scsi_disk *disk, ld_data_direction direction, uint8_t *data, size_t length,
                               const uint8_t *reply, size_t size, uint64_t allocation)
{
    if (allocation < size) {
        size = (size_t)allocation;
    }
    if (size == 0) {
        return good(0);
    }
    if (direction != LD_DATA_IN) {
        return bad_field(disk);
    }
    if (data == NULL || length < size) {
        return (ld_scsi_result){.status = LD_OVERRUN};
    }
    copy_bytes(data, reply, size);
    return good(size);
}

static ld_scsi_result inquiry(ld_scsi_disk *disk, const uint8_t *cdb, ld_data_direction direction,
                              uint8_t *data, size_t length)
{
    static const uint8_t vendor[8] = "CLOUDOS ";
    uint8_t reply[8 + 8 + LD_SERIAL_SIZE] = {0};
    size_t size;
    if ((cdb[1] & ~1u) != 0 || (cdb[1] == 0 && cdb[2] != 0)) {
        return bad_field(disk);
    }
    if (cdb[1] == 0) {
        reply[2] = 6;
        reply[3] = 2;
        reply[4] = 31;
        reply[7] = 2;
        copy_bytes(reply + 8, vendor, sizeof(vendor));
        copy_bytes(reply + 16, (const uint8_t *)"Layer Disk      0001", 20);
        size = 36;
    } else {
        reply[1] = cdb[2];
        switch (cdb[2]) {
        case 0x00:
            reply[4] = 0x00;
            reply[5] = 0x80;
            reply[6] = 0x83;
            reply[7] = 0xb0;
            size = 8;
            break;
        case 0x80:
            copy_bytes(reply + 4, disk->serial, sizeof(disk->serial));
            size = 4 + sizeof(disk->serial);
            break;
        case 0x83:
            reply[4] = 2;
            reply[5] = 1;
            reply[7] = sizeof(vendor) + sizeof(disk->serial);
            copy_bytes(reply + 8, vendor, sizeof(vendor));
            copy_bytes(reply + 8 + sizeof(vendor), disk->serial, sizeof(disk->serial));
            size = sizeof(reply);
            break;
        case 0xb0:
            put_be(reply + 8, 4, LD_MAX_TRANSFER / LD_BLOCK_SIZE);
            size = 64;
            break;
        default:
            return bad_field(disk);
        }
        put_be(reply + 2, 2, size - 4);
    }
    return response(disk, direction, data, length, reply, size, get_be(cdb + 3, 2));
}

static ld_scsi_result capacity(ld_scsi_disk *disk, const uint8_t *cdb, ld_data_direction direction,
                               uint8_t *data, size_t length)
{
    uint64_t last = disk->blocks - 1;
    uint8_t reply[32] = {0};
    if (cdb[0] == READ_CAPACITY_10) {
        if (!is_zero(cdb + 1, 8)) {
            return bad_field(disk);
        }
        put_be(reply, 4, last < UINT32_MAX ? last : UINT32_MAX);
        put_be(reply + 4, 4, LD_BLOCK_SIZE);
        return response(disk, direction, data, length, reply, 8, 8);
    }
    if (cdb[1] != 0x10 || !is_zero(cdb + 2, 8) || cdb[14] != 0) {
        return bad_field(disk);
    }
    put_be(reply, 8, last);
    put_be(reply + 8, 4, LD_BLOCK_SIZE);
    return response(disk, direction, data, length, reply, sizeof(reply), get_be(cdb + 10, 4));
}

static ld_scsi_result mode_sense(ld_scsi_disk *disk, const uint8_t *cdb, ld_data_direction direction,
                                uint8_t *data, size_t length)
{
    const bool extended = cdb[0] == MODE_SENSE_10;
    const bool long_lba = extended && (cdb[1] & 0x10) != 0;
    const uint8_t page = cdb[2] & 0x3f;
    const uint8_t control = cdb[2] >> 6;
    uint8_t reply[8 + 16 + 20] = {0};
    size_t header = extended ? 8 : 4;
    size_t descriptor = (cdb[1] & 8) != 0 ? 0 : long_lba ? 16 : 8;
    size_t size = header + descriptor + 20;
    if ((cdb[1] & ~(extended ? 0x18u : 8u)) != 0 || (page != 8 && page != 0x3f) ||
        (cdb[3] != 0 && !(page == 0x3f && cdb[3] == 0xff)) || (extended && !is_zero(cdb + 4, 3))) {
        return bad_field(disk);
    }
    if (control == 3) {
        return check(disk, 0x05, 0x39, 0);
    }
    if (extended) {
        put_be(reply, 2, size - 2);
        reply[3] = 0x10;
        reply[4] = descriptor == 16;
        put_be(reply + 6, 2, descriptor);
    } else {
        reply[0] = (uint8_t)(size - 1);
        reply[2] = 0x10;
        reply[3] = (uint8_t)descriptor;
    }
    if (descriptor == 16) {
        put_be(reply + header, 8, disk->blocks);
        put_be(reply + header + 12, 4, LD_BLOCK_SIZE);
    } else if (descriptor == 8) {
        put_be(reply + header, 4, disk->blocks <= UINT32_MAX ? disk->blocks : UINT32_MAX);
        put_be(reply + header + 5, 3, LD_BLOCK_SIZE);
    }
    reply[header + descriptor] = 8;
    reply[header + descriptor + 1] = 18;
    if (control != 1) {
        reply[header + descriptor + 2] = 1;
    }
    return response(disk, direction, data, length, reply, size, extended ? get_be(cdb + 7, 2) : cdb[4]);
}

static ld_scsi_result io_result(ld_scsi_disk *disk, ld_backend_result status, uint8_t key, uint8_t asc,
                                 uint8_t ascq, size_t length)
{
    switch (status) {
    case LD_IO_OK:
        return good(length);
    case LD_IO_FULL:
        return check(disk, 0x07, 0x27, 0x07);
    case LD_IO_STOPPED:
        return check(disk, 0x02, 0x04, 0x00);
    default:
        return check(disk, key, asc, ascq);
    }
}

ld_scsi_result ld_scsi_flush(ld_scsi_disk *disk)
{
    if (disk->blocks == 0 || disk->flush == NULL || disk->available == NULL || !disk->available(disk->context)) {
        return check(disk, 0x02, 0x04, 0x00);
    }
    return io_result(disk, disk->flush(disk->context), 0x04, 0x44, 0, 0);
}

static ld_scsi_result block_command(ld_scsi_disk *disk, const uint8_t *cdb, size_t cdb_size,
                                    ld_data_direction direction, uint8_t *data, size_t length)
{
    const bool extended = cdb_size == 16;
    const bool write = cdb[0] == WRITE_10 || cdb[0] == WRITE_16;
    const bool verify = cdb[0] == VERIFY_10 || cdb[0] == VERIFY_16;
    const bool sync = cdb[0] == SYNC_CACHE_10 || cdb[0] == SYNC_CACHE_16;
    const uint64_t lba = get_be(cdb + 2, extended ? 8 : 4);
    const uint64_t blocks = get_be(cdb + (extended ? 10 : 7), extended ? 4 : 2);
    if ((cdb[1] & ~(sync ? 0u : verify ? 0x10u : 0x18u)) != 0 || (cdb[extended ? 14 : 6] & 0xe0) != 0) {
        return bad_field(disk);
    }
    if (!sync && blocks == 0) {
        return length == 0 ? good(0) : bad_field(disk);
    }
    if (lba >= disk->blocks || blocks > disk->blocks - lba || lba > UINT64_MAX / LD_BLOCK_SIZE) {
        return check(disk, 0x05, 0x21, 0);
    }
    if (sync) {
        return length == 0 ? ld_scsi_flush(disk) : bad_field(disk);
    }
    if (blocks > LD_MAX_TRANSFER / LD_BLOCK_SIZE || lba + blocks > UINT64_MAX / LD_BLOCK_SIZE) {
        return bad_field(disk);
    }
    uint64_t offset = lba * LD_BLOCK_SIZE;
    size_t bytes = (size_t)blocks * LD_BLOCK_SIZE;
    if (verify) {
        uint8_t sector[LD_BLOCK_SIZE];
        if (length != 0) {
            return bad_field(disk);
        }
        while (bytes != 0) {
            ld_backend_result status = disk->read(disk->context, offset, sector, sizeof(sector));
            if (status != LD_IO_OK) {
                return io_result(disk, status, 0x03, 0x11, 0, 0);
            }
            offset += sizeof(sector);
            bytes -= sizeof(sector);
        }
        return good(0);
    }
    if (direction != (write ? LD_DATA_OUT : LD_DATA_IN)) {
        return bad_field(disk);
    }
    if (data == NULL || length < bytes) {
        return (ld_scsi_result){.status = LD_OVERRUN};
    }
    if (!write) {
        return io_result(disk, disk->read(disk->context, offset, data, bytes), 0x03, 0x11, 0, bytes);
    }
    if (length != bytes) {
        return bad_field(disk);
    }
    ld_backend_result status = disk->write(disk->context, offset, data, bytes);
    if (status != LD_IO_OK) {
        return io_result(disk, status, 0x03, 0x0c, 0x02, 0);
    }
    ld_scsi_result result = ld_scsi_flush(disk);
    if (result.status == LD_GOOD) {
        result.transferred = bytes;
    }
    return result;
}

static size_t command_size(uint8_t opcode)
{
    switch (opcode) {
    case TEST_UNIT_READY: case REQUEST_SENSE: case INQUIRY: case MODE_SENSE_6:
    case START_STOP_UNIT: case PREVENT_ALLOW:
        return 6;
    case READ_CAPACITY_10: case READ_10: case WRITE_10: case VERIFY_10:
    case SYNC_CACHE_10: case MODE_SENSE_10:
        return 10;
    case REPORT_LUNS:
        return 12;
    case READ_16: case WRITE_16: case VERIFY_16: case SYNC_CACHE_16: case SERVICE_ACTION_IN_16:
        return 16;
    default:
        return 0;
    }
}

ld_scsi_result ld_scsi_execute(ld_scsi_disk *disk, const uint8_t *cdb, size_t cdb_size,
                               ld_data_direction direction, void *data, size_t length)
{
    if (cdb == NULL || cdb_size == 0) {
        return bad_field(disk);
    }
    size_t expected = command_size(cdb[0]);
    if (expected == 0) {
        return check(disk, 0x05, 0x20, 0);
    }
    if (cdb_size != expected || cdb[expected - 1] != 0) {
        return bad_field(disk);
    }
    if (disk->blocks == 0 || disk->read == NULL || disk->write == NULL || disk->flush == NULL || disk->available == NULL) {
        return check(disk, 0x02, 0x04, 0);
    }
    if (cdb[0] != INQUIRY && cdb[0] != REPORT_LUNS && cdb[0] != REQUEST_SENSE) {
        if (!disk->available(disk->context)) {
            return check(disk, 0x02, 0x04, 0);
        }
        if (disk->stopped && cdb[0] != START_STOP_UNIT && cdb[0] != SYNC_CACHE_10 && cdb[0] != SYNC_CACHE_16) {
            return check(disk, 0x02, 0x04, 0x02);
        }
    }

    switch (cdb[0]) {
    case TEST_UNIT_READY:
        return length == 0 && is_zero(cdb + 1, 4) ? good(0) : bad_field(disk);
    case REQUEST_SENSE: {
        uint8_t sense[LD_SENSE_SIZE];
        if (!is_zero(cdb + 1, 3)) {
            return bad_field(disk);
        }
        ld_scsi_encode_sense(disk->pending_sense, sense);
        ld_scsi_result result = response(disk, direction, data, length, sense, sizeof(sense), cdb[4]);
        if (result.status == LD_GOOD) {
            disk->pending_sense = (ld_sense){0};
        }
        return result;
    }
    case INQUIRY:
        return inquiry(disk, cdb, direction, data, length);
    case MODE_SENSE_6: case MODE_SENSE_10:
        return mode_sense(disk, cdb, direction, data, length);
    case START_STOP_UNIT: {
        if (length != 0 || !is_zero(cdb + 1, 3) || (cdb[4] & ~1u) != 0) {
            return bad_field(disk);
        }
        ld_scsi_result result = cdb[4] == 0 ? ld_scsi_flush(disk) : good(0);
        if (result.status == LD_GOOD) {
            disk->stopped = cdb[4] == 0;
        }
        return result;
    }
    case PREVENT_ALLOW:
        return length == 0 && is_zero(cdb + 1, 3) && cdb[4] <= 1 ? good(0) : bad_field(disk);
    case READ_CAPACITY_10: case SERVICE_ACTION_IN_16:
        return capacity(disk, cdb, direction, data, length);
    case REPORT_LUNS: {
        uint8_t reply[16] = {0};
        uint64_t allocation = get_be(cdb + 6, 4);
        if (cdb[1] != 0 || cdb[2] > 2 || !is_zero(cdb + 3, 3) || cdb[10] != 0 || allocation < 16) {
            return bad_field(disk);
        }
        if (cdb[2] != 1) {
            reply[3] = 8;
        }
        return response(disk, direction, data, length, reply, reply[3] == 0 ? 8 : 16, allocation);
    }
    default:
        return block_command(disk, cdb, cdb_size, direction, data, length);
    }
}
