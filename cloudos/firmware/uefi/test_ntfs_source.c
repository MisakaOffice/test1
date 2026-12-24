#include "virtual_disk.h"

#include <assert.h>
#include <stdio.h>
#include <string.h>

enum { SECTOR = 512, CLUSTER = 4096, RECORD = 1024, RUN_CLUSTERS = 1 << 20 };
#define VOLUME_SIZE (UINT64_C(6) << 30)
#define ACTIVE_SIZE ((UINT64_C(2) + RUN_CLUSTERS) * CLUSTER)
#define FORMATTED_HIGH_OFFSET ((UINT64_C(4) << 30) + 4093)

static uint8_t low_disk[120 * CLUSTER];
static size_t bytes_read;
static size_t sfs_calls;
static efi_boot_services services;
static efi_status injected_read_status;
static size_t high_bytes_read;
static const efi_handle source = (efi_handle)(uintptr_t)1;
static uint8_t source_path[52] = {1, 1, 6, 0, 1, 0, 4, 1, 42, 0, 1};
static const layer_config config = {
    .volume = {0x12, 0x34}, .dir = "\\IMAGES\\demo", .image = "active.qcow2"
};

static void put_le(uint8_t *bytes, size_t size, uint64_t value)
{
    for (size_t index = 0; index < size; ++index) {
        bytes[index] = (uint8_t)value;
        value >>= 8;
    }
}

static void put_be(uint8_t *bytes, size_t size, uint64_t value)
{
    while (size != 0) {
        bytes[--size] = (uint8_t)value;
        value >>= 8;
    }
}

static uint64_t reference(unsigned number)
{
    return (UINT64_C(1) << 48) | number;
}

static uint8_t *file_record(unsigned number)
{
    return number < 16 ? low_disk + 4 * CLUSTER + number * RECORD
        : low_disk + 24 * CLUSTER + (number - 16) * RECORD;
}

static void protect_record(uint8_t *record, size_t size, size_t update)
{
    put_le(record + 4, 2, update);
    put_le(record + 6, 2, 1 + size / SECTOR);
    put_le(record + update, 2, 0x1234);
    for (size_t index = 1; index <= size / SECTOR; ++index) {
        memcpy(record + update + index * 2, record + index * SECTOR - 2, 2);
        put_le(record + index * SECTOR - 2, 2, 0x1234);
    }
}

static uint8_t *begin_record(unsigned number, bool directory, size_t *position)
{
    uint8_t *record = file_record(number);
    memset(record, 0, RECORD);
    memcpy(record, "FILE", 4);
    put_le(record + 16, 2, 1);
    put_le(record + 18, 2, 1);
    put_le(record + 20, 2, 56);
    put_le(record + 22, 2, directory ? 3 : 1);
    put_le(record + 28, 4, RECORD);
    put_le(record + 44, 4, number);
    *position = 56;
    return record;
}

static void end_record(uint8_t *record, size_t position)
{
    assert(position + 8 <= RECORD);
    put_le(record + position, 4, UINT32_MAX);
    put_le(record + 24, 4, position + 8);
    protect_record(record, RECORD, 48);
}

static size_t align8(size_t size)
{
    return (size + 7) & ~(size_t)7;
}

static size_t filename(uint8_t *bytes, unsigned parent, const char *name)
{
    size_t length = strlen(name);
    put_le(bytes, 8, reference(parent));
    bytes[64] = (uint8_t)length;
    bytes[65] = 1;
    for (size_t index = 0; index < length; ++index) {
        put_le(bytes + 66 + index * 2, 2, (uint8_t)name[index]);
    }
    return 66 + length * 2;
}

static uint8_t *attribute(uint8_t *record, size_t *position, uint32_t type, bool nonresident,
                          bool index, size_t value_offset, size_t length)
{
    size_t size = align8(value_offset + length);
    assert(*position + size <= RECORD);
    uint8_t *entry = record + *position;
    *position += size;
    put_le(entry, 4, type);
    put_le(entry + 4, 4, size);
    entry[8] = nonresident;
    if (index) {
        entry[9] = 4;
        put_le(entry + 10, 2, nonresident ? 64 : 24);
        memcpy(entry + (nonresident ? 64 : 24), "$\0I\x00" "3\x00" "0\0", 8);
    }
    return entry;
}

static void resident(uint8_t *record, size_t *position, uint32_t type, bool index,
                     const uint8_t *value, size_t length)
{
    size_t offset = index ? 32 : 24;
    uint8_t *entry = attribute(record, position, type, false, index, offset, length);
    put_le(entry + 16, 4, length);
    put_le(entry + 20, 2, offset);
    memcpy(entry + offset, value, length);
}

static void nonresident(uint8_t *record, size_t *position, uint32_t type, bool index,
                        uint64_t length, uint16_t flags, const uint8_t *runs, size_t run_size)
{
    size_t offset = index ? 72 : 64;
    uint8_t *entry = attribute(record, position, type, true, index, offset, run_size);
    put_le(entry + 12, 2, flags);
    put_le(entry + 24, 8, (length - 1) / CLUSTER);
    put_le(entry + 32, 2, offset);
    put_le(entry + 40, 8, length);
    put_le(entry + 48, 8, length);
    put_le(entry + 56, 8, length);
    memcpy(entry + offset, runs, run_size);
}

static void add_identity(uint8_t *record, size_t *position, unsigned parent, const char *name, uint32_t flags)
{
    uint8_t standard[48] = {0};
    uint8_t key[128] = {0};
    put_le(standard + 32, 4, flags);
    resident(record, position, 0x10, false, standard, sizeof(standard));
    if (name != NULL) {
        size_t length = filename(key, parent, name);
        resident(record, position, 0x30, false, key, length);
    }
}

static size_t index_entry(uint8_t *entry, unsigned parent, unsigned number, const char *name)
{
    size_t key_size = filename(entry + 16, parent, name);
    size_t length = align8(16 + key_size);
    put_le(entry, 8, reference(number));
    put_le(entry + 8, 2, length);
    put_le(entry + 10, 2, key_size);
    return length;
}

static size_t end_index(uint8_t *header, size_t first, size_t end, size_t capacity, bool branch)
{
    put_le(header + end + 8, 2, branch ? 24 : 16);
    put_le(header + end + 12, 2, branch ? 3 : 2);
    size_t used = end + (branch ? 24 : 16);
    put_le(header, 4, first);
    put_le(header + 4, 4, used);
    put_le(header + 8, 4, capacity == 0 ? used : capacity);
    header[12] = branch;
    return used;
}

static void add_directory(unsigned number, unsigned parent, const char *name,
                          unsigned child, const char *child_name, const char *extra)
{
    size_t position;
    uint8_t *record = begin_record(number, true, &position);
    add_identity(record, &position, parent, name, 0);
    uint8_t root[256] = {0};
    put_le(root, 4, 0x30);
    put_le(root + 4, 4, 1);
    put_le(root + 8, 4, CLUSTER);
    root[12] = 1;
    size_t end = 16;
    if (child_name != NULL) {
        end += index_entry(root + 16 + end, number, child, child_name);
    }
    size_t length = 16 + end_index(root + 16, 16, end, 0, child_name == NULL);
    resident(record, &position, 0x90, true, root, length);
    if (child_name == NULL) {
        const uint8_t runs[] = {0x11, 1, 50, 0};
        const uint8_t bitmap = 1;
        nonresident(record, &position, 0xa0, true, CLUSTER, 0, runs, sizeof(runs));
        resident(record, &position, 0xb0, true, &bitmap, 1);
        uint8_t *block = low_disk + 50 * CLUSTER;
        memcpy(block, "INDX", 4);
        end = 40;
        end += index_entry(block + 24 + end, number, 18, "Active.QCOW2");
        end += index_entry(block + 24 + end, number, 19, "Parent.QCOW2");
        if (extra != NULL) {
            size_t length = index_entry(block + 24 + end, number, 19, extra);
            if (extra[0] == '~') {
                put_le(block + 24 + end + 16 + 66, 2, 0x017f);
            }
            end += length;
        }
        end_index(block + 24, 40, end, CLUSTER - 24, false);
        protect_record(block, CLUSTER, 40);
    }
    end_record(record, position);
}

static void make_qcow(uint8_t *image, const char *backing)
{
    put_be(image, 4, 0x514649fb);
    put_be(image + 4, 4, 2);
    put_be(image + 20, 4, 9);
    put_be(image + 24, 8, 512);
    put_be(image + 36, 4, 1);
    put_be(image + 40, 8, 1536);
    put_be(image + 48, 8, 512);
    put_be(image + 56, 4, 1);
    put_be(image + 512, 8, 1024);
    for (size_t index = 0; index < 6; ++index) {
        put_be(image + 1024 + index * 2, 2, 1);
    }
    if (backing != NULL) {
        put_be(image + 8, 8, 80);
        put_be(image + 16, 4, strlen(backing));
        memcpy(image + 80, backing, strlen(backing));
    } else {
        put_be(image + 1536, 8, 2048);
        put_be(image + 2048, 8, 2560);
        memset(image + 2560, 0xa8, SECTOR);
    }
}

static void make_volume(uint32_t attributes, uint16_t data_flags, const char *extra)
{
    memset(low_disk, 0, sizeof(low_disk));
    uint8_t *boot = low_disk;
    memcpy(boot, "\xeb\x52\x90" "NTFS    ", 11);
    put_le(boot + 11, 2, SECTOR);
    boot[13] = CLUSTER / SECTOR;
    boot[21] = 0xf8;
    put_le(boot + 40, 8, VOLUME_SIZE / SECTOR - 1);
    put_le(boot + 48, 8, 4);
    put_le(boot + 56, 8, 2);
    boot[64] = (uint8_t)-10;
    boot[68] = 1;
    put_le(boot + 510, 2, 0xaa55);

    size_t position;
    uint8_t *record = begin_record(0, false, &position);
    const uint8_t mft_runs[] = {0x11, 4, 4, 0x11, 4, 20, 0};
    nonresident(record, &position, 0x80, false, 8 * CLUSTER, 0, mft_runs, sizeof(mft_runs));
    end_record(record, position);
    record = begin_record(3, false, &position);
    const uint8_t version[12] = {[8] = 3, [9] = 1};
    resident(record, &position, 0x70, false, version, sizeof(version));
    end_record(record, position);
    record = begin_record(10, false, &position);
    const uint8_t upcase_runs[] = {0x11, 32, 80, 0};
    nonresident(record, &position, 0x80, false, 32 * CLUSTER, 0, upcase_runs, sizeof(upcase_runs));
    const uint8_t upcase_info[32] = {0};
    uint8_t *info = attribute(record, &position, 0x80, false, false, 40, sizeof(upcase_info));
    info[9] = 5;
    put_le(info + 10, 2, 24);
    put_le(info + 16, 4, sizeof(upcase_info));
    put_le(info + 20, 2, 40);
    memcpy(info + 24, "$\0I\0n\0f\0o", 10);
    memcpy(info + 40, upcase_info, sizeof(upcase_info));
    end_record(record, position);
    for (size_t index = 0; index < 128; ++index) {
        put_le(low_disk + 80 * CLUSTER + 2 * index, 2,
            index >= 'a' && index <= 'z' ? index - ('a' - 'A') : index);
    }

    put_le(low_disk + 80 * CLUSTER + 2 * 0x017f, 2, 'S');
    add_directory(5, 5, NULL, 16, "Images", NULL);
    add_directory(16, 5, "Images", 17, "Demo", NULL);
    add_directory(17, 16, "Demo", 0, NULL, extra);
    record = begin_record(18, false, &position);
    add_identity(record, &position, 17, "Active.QCOW2", attributes);
    const uint8_t active_runs[] = {0x11, 1, 40, 0x13, 0, 0, 0x10, 80, 0x11, 1, 0xc8, 0};
    nonresident(record, &position, 0x80, false, ACTIVE_SIZE, data_flags, active_runs, sizeof(active_runs));
    end_record(record, position);
    record = begin_record(19, false, &position);
    add_identity(record, &position, 17, "Parent.QCOW2", 0);
    const uint8_t parent_runs[] = {0x11, 1, 42, 0};
    nonresident(record, &position, 0x80, false, CLUSTER, 0, parent_runs, sizeof(parent_runs));
    end_record(record, position);

    make_qcow(low_disk + 40 * CLUSTER, "parent.qcow2");
    make_qcow(low_disk + 42 * CLUSTER, NULL);
    memset(low_disk + 64 * CLUSTER, 0x5a, CLUSTER);
}

static efi_status EFIAPI disk_read(efi_disk_io *protocol, uint32_t media, uint64_t offset,
                                  size_t length, void *out)
{
    assert(protocol != NULL && media == 11);
    assert(offset <= VOLUME_SIZE && length <= VOLUME_SIZE - offset && length <= 1u << 20);
    if (injected_read_status != EFI_SUCCESS) {
        return injected_read_status;
    }
    bytes_read += length;
    if (offset > UINT32_MAX) {
        high_bytes_read += length;
    }
    if (offset < sizeof(low_disk)) {
        assert(length <= sizeof(low_disk) - offset);
        memcpy(out, low_disk + (size_t)offset, length);
    } else {
        memset(out, 0xab, length);
    }
    return EFI_SUCCESS;
}

static efi_status EFIAPI handle_protocol(efi_handle handle, const efi_guid *guid, void **interface)
{
    static efi_block_io_media media = {
        .media_id = 11, .media_present = 1, .logical_partition = 1, .block_size = SECTOR,
        .last_block = VOLUME_SIZE / SECTOR - 1,
    };
    static efi_block_io block = {.media = &media};
    static efi_disk_io disk = {.read_disk = disk_read};
    static const struct {
        uint32_t revision, type;
        uint8_t padding[8];
        uint8_t type_guid[16], unique_guid[16];
    } partition = {.revision = 0x1000, .type = 2, .type_guid = {0xa2}, .unique_guid = {0x12, 0x34}};
    assert(handle == source);
    if (guid == &efi_device_path_guid) {
        *interface = source_path;
    } else if (guid == &efi_block_io_guid) {
        *interface = &block;
    } else if (guid == &efi_disk_io_guid) {
        *interface = &disk;
    } else if (guid == &efi_partition_info_guid) {
        *interface = (void *)&partition;
    } else {
        assert(guid == &efi_simple_fs_guid);
        ++sfs_calls;
        return EFI_UNSUPPORTED;
    }
    return EFI_SUCCESS;
}

static int volume_read(void *context, uint64_t offset, void *out, size_t length)
{
    return disk_read(context, 11, offset, length, out) == EFI_SUCCESS ? 0 : -1;
}

static void test_verified_flags(void)
{
    ntfs_volume volume;
    efi_disk_io source_io = {.read_disk = disk_read};
    make_volume(0, 0, NULL);
    assert(ntfs_mount_verified_cache(&volume, volume_read, &source_io, VOLUME_SIZE, SECTOR, 0x80) == NTFS_UNSUPPORTED);
    uint8_t *flags = file_record(3) + 56 + 24 + 10;
    put_le(flags, 2, 0x80);
    assert(ntfs_mount(&volume, volume_read, &source_io, VOLUME_SIZE, SECTOR) == NTFS_UNSUPPORTED);
    assert(ntfs_mount_verified_cache(&volume, volume_read, &source_io, VOLUME_SIZE, SECTOR, 0x80) == NTFS_OK);
    put_le(flags, 2, 0x81);
    assert(ntfs_mount_verified_cache(&volume, volume_read, &source_io, VOLUME_SIZE, SECTOR, 0x80) == NTFS_UNSUPPORTED);
    assert(ntfs_mount_verified_cache(&volume, volume_read, &source_io, VOLUME_SIZE, SECTOR, 0x81) == NTFS_UNSUPPORTED);
    put_le(flags, 2, 1);
    assert(ntfs_mount_verified_cache(&volume, volume_read, &source_io, VOLUME_SIZE, SECTOR, 1) == NTFS_UNSUPPORTED);
}

static void test_large_chain_without_sfs(void)
{
    virtual_disk disk = {.bs = &services};
    make_volume(0, 0, NULL);
    assert(virtual_disk_open(&disk, source, &config) == EFI_SUCCESS);
    assert(sfs_calls == 0 && disk.root == NULL && disk.directory == NULL);
    assert(disk.files[0].size == ACTIVE_SIZE && disk.layers[0].parent == &disk.layers[1]);
    const uint64_t offset = ACTIVE_SIZE - CLUSTER - 3;
    uint8_t out[8];
    assert(offset > UINT32_MAX && image_read_at(&disk.files[0], offset, out, sizeof(out)) == 0);
    assert(out[0] == 0xab && out[2] == 0xab && out[3] == 0x5a && out[7] == 0x5a);
    assert(high_bytes_read == 3);
    assert(image_read_at(&disk.files[0], ACTIVE_SIZE - 1, out, sizeof(out)) != 0);
    assert(cq_read(disk.layers, 0, out, sizeof(out)) == 0 && out[0] == 0xa8);
    assert(bytes_read < 64 * 1024);
    assert(virtual_disk_remove(&disk) == EFI_SUCCESS);
}

static void expect_rejection_at(efi_status expected, unsigned line)
{
    virtual_disk disk = {.bs = &services};
    efi_status actual = virtual_disk_open(&disk, source, &config);
    if (actual != expected) {
        fprintf(stderr, "case at line %u: expected 0x%llx, got 0x%llx\n", line,
            (unsigned long long)expected, (unsigned long long)actual);
    }
    assert(actual == expected);
    assert(sfs_calls == 0 && virtual_disk_remove(&disk) == EFI_SUCCESS);
}

#define expect_rejection(status) expect_rejection_at(status, __LINE__)

static void test_rejections(void)
{
    make_volume(0x400, 0, NULL);
    expect_rejection(EFI_UNSUPPORTED);
    make_volume(0, 0x8000, NULL);
    expect_rejection(EFI_UNSUPPORTED);
    make_volume(0, 0, "active.qcow2");
    expect_rejection(EFI_VOLUME_CORRUPTED);
    make_volume(0, 0, NULL);
    file_record(17)[SECTOR - 2] ^= 1;
    expect_rejection(EFI_VOLUME_CORRUPTED);
    make_volume(0, 0, NULL);
    low_disk[50 * CLUSTER + 2 * SECTOR - 2] ^= 1;
    expect_rejection(EFI_VOLUME_CORRUPTED);
    make_volume(0, 0, NULL);
    put_le(file_record(18) + 16, 2, 2);
    expect_rejection(EFI_VOLUME_CORRUPTED);
    make_volume(0, 0, NULL);
    put_le(file_record(18) + 44, 4, 19);
    expect_rejection(EFI_VOLUME_CORRUPTED);
    make_volume(0, 0, NULL);
    put_le(file_record(18) + 18, 2, 2);
    expect_rejection(EFI_UNSUPPORTED);
    make_volume(0, 0, NULL);
    uint8_t *file = file_record(18);
    size_t data = 56 + align8(24 + 48) + align8(24 + 66 + 2 * strlen("Active.QCOW2"));
    put_le(file + data, 4, 0xc0);
    expect_rejection(EFI_UNSUPPORTED);
    make_volume(0, 0, NULL);
    file[data + 64] = 0x01;
    expect_rejection(EFI_UNSUPPORTED);
    make_volume(0, 0, NULL);
    file[data + 66] = 0xff;
    expect_rejection(EFI_VOLUME_CORRUPTED);
    make_volume(0, 0, NULL);
    memset(file + data + 56, 0, 8);
    expect_rejection(EFI_UNSUPPORTED);
    make_volume(0, 0, NULL);
    file[data + 64 + 9] = 0x11;
    expect_rejection(EFI_VOLUME_CORRUPTED);
    make_volume(0, 0, NULL);
    uint8_t *first_key = low_disk + 50 * CLUSTER + 24 + 40;
    first_key[16 + 65] = 2;
    expect_rejection(EFI_UNSUPPORTED);
    make_volume(0, 0, NULL);
    first_key[6] = 2;
    expect_rejection(EFI_VOLUME_CORRUPTED);
    make_volume(0, 0, NULL);
    put_le(first_key + 16, 8, reference(5));
    expect_rejection(EFI_VOLUME_CORRUPTED);
    make_volume(0, 0, NULL);
    uint8_t *index_root = file_record(17) + 56 + align8(24 + 48) + align8(24 + 66 + 2 * strlen("Demo")) + 32;
    put_le(index_root + 48, 8, 4096);
    expect_rejection(EFI_VOLUME_CORRUPTED);
    make_volume(0, 0, NULL);
    uint8_t *bitmap = index_root + 56 + align8(72 + 4) + 32;
    *bitmap = 0;
    expect_rejection(EFI_VOLUME_CORRUPTED);
    make_volume(0, 0, "~ame.qcow2");
    layer_config confusable = config;
    strcpy(confusable.image, "same.qcow2");
    virtual_disk disk = {.bs = &services};
    assert(virtual_disk_open(&disk, source, &confusable) == EFI_UNSUPPORTED);
    assert(sfs_calls == 0 && virtual_disk_remove(&disk) == EFI_SUCCESS);
    injected_read_status = EFI_MEDIA_CHANGED;
    expect_rejection(EFI_DEVICE_ERROR);
    injected_read_status = EFI_SUCCESS;
}

static int file_read_at(void *context, uint64_t offset, void *out, size_t length)
{
    FILE *file = context;
    if (offset > INT64_MAX) {
        return -1;
    }
#ifdef _WIN32
    int status = _fseeki64(file, (int64_t)offset, SEEK_SET);
#else
    int status = fseek(file, (long)offset, SEEK_SET);
#endif
    return status == 0 && fread(out, 1, length, file) == length ? 0 : -1;
}

static int test_formatted_file(const char *path, bool large)
{
    FILE *file = fopen(path, "rb");
    assert(file != NULL);
#ifdef _WIN32
    assert(_fseeki64(file, 0, SEEK_END) == 0);
    int64_t size = _ftelli64(file);
#else
    assert(fseek(file, 0, SEEK_END) == 0);
    int64_t size = ftell(file);
#endif
    assert(size > 0);
    ntfs_volume volume;
    ntfs_status status = ntfs_mount(&volume, file_read_at, file, (uint64_t)size, SECTOR);
    if (status != NTFS_OK) {
        fprintf(stderr, "formatted NTFS mount: status %d\n", status);
        fclose(file);
        return 1;
    }
    uint64_t directory;
    status = ntfs_find_directory(&volume, "\\IMAGES\\demo", &directory);
    if (status != NTFS_OK) {
        fprintf(stderr, "formatted NTFS directory: status %d\n", status);
        fclose(file);
        return 1;
    }
    const char *names[] = {"active.qcow2", "PARENT.QCOW2"};
    for (size_t index = 0; index < sizeof(names) / sizeof(*names); ++index) {
        ntfs_stream stream;
        status = ntfs_open_file(&volume, directory, names[index], &stream);
        if (status != NTFS_OK) {
            fprintf(stderr, "formatted NTFS %s: status %d\n", names[index], status);
            fclose(file);
            return 1;
        }
        uint8_t buffer[16];
        bool high = large && index == 0;
        assert(stream.size == (high ? FORMATTED_HIGH_OFFSET + sizeof(buffer) : 8192));
        assert(ntfs_read_file(&volume, &stream, CLUSTER - 5, buffer, sizeof(buffer)) == 0);
        for (size_t byte = 0; byte < sizeof(buffer); ++byte) {
            assert(buffer[byte] == 0x5c);
        }
        if (high) {
            assert(ntfs_read_file(&volume, &stream, FORMATTED_HIGH_OFFSET, buffer, sizeof(buffer)) == 0);
            for (size_t byte = 0; byte < sizeof(buffer); ++byte) {
                assert(buffer[byte] == 0xd7);
            }
        }
        assert(ntfs_read_file(&volume, &stream, stream.size - 1, buffer, sizeof(buffer)) != 0);
    }
    assert(fclose(file) == 0);
    puts(large ? "formatted NTFS ordinary file tests passed, including >4 GiB data"
               : "formatted NTFS ordinary file tests passed");
    return 0;
}

int main(int argc, char **argv)
{
    if (argc == 2) {
        return test_formatted_file(argv[1], false);
    }
    if (argc == 3 && strcmp(argv[1], "--large") == 0) {
        return test_formatted_file(argv[2], true);
    }
    assert(argc == 1);
    put_le(source_path + 22, 8, VOLUME_SIZE / SECTOR);
    memcpy(source_path + 30, config.volume, sizeof(config.volume));
    memcpy(source_path + 46, "\x02\x02\x7f\xff\x04\0", 6);
    services.handle_protocol = handle_protocol;
    test_verified_flags();
    test_large_chain_without_sfs();
    test_rejections();
    puts("NTFS source host tests passed");
    return 0;
}
