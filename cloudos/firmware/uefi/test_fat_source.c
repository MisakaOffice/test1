#include "fat_source.h"

#include <assert.h>
#include <stdio.h>
#include <string.h>

enum { SECTOR = 512, VOLUME_SECTORS = 8192, FAT_START = 1, ROOT_START = 34, DATA_START = 35 };
static uint8_t volume_data[VOLUME_SECTORS * SECTOR];

static int read_disk(void *context, uint64_t offset, void *out, size_t length)
{
    assert(context == volume_data);
    assert(offset <= sizeof(volume_data) && length <= sizeof(volume_data) - offset);
    memcpy(out, volume_data + offset, length);
    return 0;
}

static void put_le(uint8_t *bytes, size_t size, uint32_t value)
{
    for (size_t index = 0; index < size; ++index) {
        bytes[index] = (uint8_t)value;
        value >>= 8;
    }
}

static void add_entry(uint8_t *entry, const char *name, uint8_t attributes, uint32_t cluster, uint32_t size)
{
    memcpy(entry, name, 11);
    entry[11] = attributes;
    put_le(entry + 26, 2, cluster);
    put_le(entry + 28, 4, size);
}

static void add_lfn(uint8_t *entry, const char *name, const char *sfn)
{
    const uint8_t offsets[] = {1, 3, 5, 7, 9, 14, 16, 18, 20, 22, 24, 28, 30};
    uint8_t checksum = 0;
    for (size_t index = 0; index < 11; ++index) {
        checksum = (uint8_t)((checksum >> 1) + ((checksum & 1u) << 7) + (uint8_t)sfn[index]);
    }
    entry[0] = 0x41;
    entry[11] = 0x0f;
    entry[13] = checksum;
    size_t length = strlen(name);
    assert(length <= 13);
    for (size_t index = 0; index < 13; ++index) {
        put_le(entry + offsets[index], 2, index < length ? (uint8_t)name[index] : (index == length ? 0 : 0xffff));
    }
}

int main(void)
{
    uint8_t *boot = volume_data;
    boot[0] = 0xeb;
    boot[2] = 0x90;
    put_le(boot + 11, 2, SECTOR);
    boot[13] = 1;
    put_le(boot + 14, 2, 1);
    boot[16] = 1;
    put_le(boot + 17, 2, 16);
    put_le(boot + 19, 2, VOLUME_SECTORS);
    boot[21] = 0xf8;
    put_le(boot + 22, 2, 33);
    boot[510] = 0x55;
    boot[511] = 0xaa;
    uint8_t *fat = volume_data + FAT_START * SECTOR;
    put_le(fat, 2, 0xfff8);
    put_le(fat + 2, 2, 0xffff);
    put_le(fat + 4, 2, 0xffff);
    put_le(fat + 6, 2, 5);
    put_le(fat + 10, 2, 0xffff);
    add_entry(volume_data + ROOT_START * SECTOR, "DATA       ", 0x10, 2, 0);
    uint8_t *directory = volume_data + DATA_START * SECTOR;
    add_lfn(directory, "active.qcow2", "ACTIVE~1QCO");
    add_entry(directory + 32, "ACTIVE~1QCO", 0x20, 3, 700);
    memset(directory + SECTOR, 0xa1, SECTOR);
    memset(directory + 3 * SECTOR, 0xb2, SECTOR);

    fat_volume volume;
    assert(fat_mount(&volume, read_disk, volume_data, sizeof(volume_data)) == FAT_OK);
    uint32_t dir;
    assert(fat_find_directory(&volume, "\\data", &dir) == FAT_OK);
    assert(fat_find_directory(&volume, "\\absent", &dir) == FAT_MISSING);
    assert(fat_find_directory(&volume, "\\data", &dir) == FAT_OK);
    uint32_t first;
    assert(fat_find_file(&volume, dir, "active.qcow2", 700, &first) == FAT_OK);
    assert(first == 3);
    assert(fat_find_file(&volume, dir, "active.qcow2", 699, &first) == FAT_INVALID);
    uint32_t clusters[2];
    assert(fat_build_map(&volume, 3, clusters, 2) == FAT_OK);
    assert(clusters[0] == 3 && clusters[1] == 5);
    uint8_t output[100];
    assert(fat_read_file(&volume, clusters, 700, 480, output, sizeof(output)) == 0);
    for (size_t index = 0; index < sizeof(output); ++index) {
        assert(output[index] == (index < 32 ? 0xa1 : 0xb2));
    }
    assert(fat_read_file(&volume, clusters, 700, 650, output, sizeof(output)) != 0);
    put_le(fat + 10, 2, 3);
    assert(fat_mount(&volume, read_disk, volume_data, sizeof(volume_data)) == FAT_OK);
    assert(fat_build_map(&volume, 3, clusters, 2) == FAT_INVALID);
    memset(directory, 0xe5, SECTOR);
    put_le(fat + 4, 2, 2);
    assert(fat_mount(&volume, read_disk, volume_data, sizeof(volume_data)) == FAT_OK);
    assert(fat_find_file(&volume, dir, "missing.qcow2", 700, &first) == FAT_INVALID);
    puts("FAT source host tests passed");
    return 0;
}
