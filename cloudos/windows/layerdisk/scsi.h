#ifndef CLOUDOS_LAYERDISK_SCSI_H
#define CLOUDOS_LAYERDISK_SCSI_H

#include <stddef.h>
#include <stdint.h>

#define LD_BLOCK_SIZE 512u
#define LD_MAX_TRANSFER (64u * 1024u)
#define LD_SENSE_SIZE 18u
#define LD_SERIAL_SIZE 48u

typedef enum {
    LD_IO_OK,
    LD_IO_ERROR,
    LD_IO_FULL,
    LD_IO_STOPPED
} ld_backend_result;

typedef enum {
    LD_NO_DATA,
    LD_DATA_IN,
    LD_DATA_OUT,
    LD_BAD_DIRECTION
} ld_data_direction;

typedef enum {
    LD_GOOD,
    LD_CHECK,
    LD_OVERRUN
} ld_scsi_status;

typedef struct {
    uint8_t key;
    uint8_t asc;
    uint8_t ascq;
} ld_sense;

typedef struct {
    ld_scsi_status status;
    size_t transferred;
    ld_sense sense;
} ld_scsi_result;

typedef struct {
    uint64_t blocks;
    void *context;
    ld_backend_result (*read)(void *context, uint64_t offset, void *data, size_t length);
    ld_backend_result (*write)(void *context, uint64_t offset, const void *data, size_t length);
    ld_backend_result (*flush)(void *context);
    int (*available)(void *context);
    uint8_t serial[LD_SERIAL_SIZE];
    ld_sense pending_sense;
    int stopped;
} ld_scsi_disk;

void ld_scsi_set_id(ld_scsi_disk *disk, const uint8_t partition[16], uint64_t file_id);
void ld_scsi_encode_sense(ld_sense sense, uint8_t data[LD_SENSE_SIZE]);
ld_scsi_result ld_scsi_flush(ld_scsi_disk *disk);
ld_scsi_result ld_scsi_execute(ld_scsi_disk *disk, const uint8_t *cdb, size_t cdb_size,
                               ld_data_direction direction, void *data, size_t length);

#endif
