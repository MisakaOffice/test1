#define _GNU_SOURCE
#define _FILE_OFFSET_BITS 64
#include <errno.h>
#include <fcntl.h>
#include <stdarg.h>
#include <stdbool.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <time.h>
#include <unistd.h>
#include <ntfs-3g/volume.h>
#include <ntfs-3g/dir.h>
#include <ntfs-3g/runlist.h>
#include <ntfs-3g/unistr.h>

#define MIB INT64_C(1048576)
#define VOLUME_BYTES (6 * 1024 * MIB)
#define HIGH_CLUSTER (4112 * MIB)
#define SPARSE_PREFIX MIB

static const struct {
    const char *name;
    int64_t size;
    bool sparse;
} files[] = {
    {"image.qcow2", 4 * MIB, false}, {"version.qcow2", MIB, false},
    {"active.qcow2", HIGH_CLUSTER + 65536, false}, {"sparse.qcow2", 2 * MIB, true},
};

static void check(bool ok, const char *message)
{
    if (!ok) {
        fprintf(stderr, "%s: %s\n", message, errno ? strerror(errno) : "unexpected fixture state");
        exit(1);
    }
}

static void emit(const void *bytes, size_t length)
{
    check(fwrite(bytes, 1, length, stdout) == length, "write template");
}

static void emit_number(uint64_t value)
{
    unsigned char bytes[8];
    for (size_t index = 0; index < sizeof(bytes); index++, value >>= 8)
        bytes[index] = (unsigned char)value;
    emit(bytes, sizeof(bytes));
}

static ntfs_inode *create(ntfs_inode *parent, const char *name, mode_t type)
{
    ntfschar *wide = NULL;
    int length = ntfs_mbstoucs(name, &wide);
    check(length > 0 && length <= 255, "encode fixture name");
    ntfs_inode *inode = ntfs_create(parent, 0, wide, (u8)length, type);
    free(wide);
    check(inode != NULL, name);
    inode->creation_time = inode->last_data_change_time = 0;
    inode->last_mft_change_time = inode->last_access_time = 0;
    ntfs_inode_mark_dirty(inode);
    return inode;
}

static void initialize(ntfs_attr *data)
{
    ntfs_attr_search_ctx *ctx = ntfs_attr_get_search_ctx(data->ni, NULL);
    check(ctx && !ntfs_attr_lookup(AT_DATA, AT_UNNAMED, 0, CASE_SENSITIVE, 0, NULL, 0, ctx), "find $DATA");
    check(ctx->attr->non_resident && !sle64_to_cpu(ctx->attr->lowest_vcn), "first nonresident extent");
    ctx->attr->initialized_size = cpu_to_sle64(data->data_size);
    ntfs_inode_mark_dirty(ctx->ntfs_ino);
    ntfs_attr_put_search_ctx(ctx);
}

static void populate(void)
{
    ntfs_volume *volume = ntfs_mount("volume.img", NTFS_MNT_EXCLUSIVE);
    check(volume != NULL, "open clean NTFS image");
    ntfs_inode *root = ntfs_inode_open(volume, FILE_root);
    check(root != NULL, "open root");
    ntfs_inode *parent = create(root, "TCI", S_IFDIR);
    ntfs_inode *directory = create(parent, "DEMO", S_IFDIR);
    for (size_t index = 0; index < sizeof(files) / sizeof(files[0]); index++) {
        ntfs_inode *inode = create(directory, files[index].name, S_IFREG);
        ntfs_attr *data = ntfs_attr_open(inode, AT_DATA, AT_UNNAMED, 0);
        check(data != NULL, "open fixture $DATA");
        check(!ntfs_attr_truncate_solid(data, files[index].sparse ? SPARSE_PREFIX : files[index].size), "allocate ordinary NTFS clusters");
        if (files[index].sparse)
            check(!ntfs_attr_truncate(data, files[index].size), "append an NTFS sparse run");
        initialize(data);
        ntfs_attr_close(data);
        check(!ntfs_inode_close_in_dir(inode, directory), "flush fixture inode in its parent");
    }
    check(!ntfs_inode_close_in_dir(directory, parent) && !ntfs_inode_close_in_dir(parent, root) &&
          !ntfs_inode_close(root), "flush directories");
    check(!ntfs_umount(volume, false), "close NTFS image");
}

static void emit_layout(void)
{
    ntfs_volume *volume = ntfs_mount("volume.img", NTFS_MNT_RDONLY | NTFS_MNT_FORENSIC);
    check(volume && volume->major_ver == 3 && volume->minor_ver == 1 && volume->cluster_size == 4096,
          "reopen NTFS 3.1 with 4 KiB clusters");
    for (size_t index = 0; index < sizeof(files) / sizeof(files[0]); index++) {
        char path[80];
        snprintf(path, sizeof(path), "/TCI/DEMO/%s", files[index].name);
        ntfs_inode *inode = ntfs_pathname_to_inode(volume, NULL, path);
        check(inode != NULL, path);
        ntfs_attr *data = ntfs_attr_open(inode, AT_DATA, AT_UNNAMED, 0);
        check(data && NAttrNonResident(data) && data->data_size == files[index].size &&
              data->initialized_size == data->data_size && !ntfs_attr_map_whole_runlist(data), "read fixture $DATA");
        uint16_t flags = le16_to_cpu(data->data_flags);
        check(flags == (files[index].sparse ? 0x8000 : 0), "verify NTFS $DATA flags");
        uint64_t runs = 0;
        for (const runlist_element *run = data->rl; run->length; run++)
            runs++;
        emit_number((uint64_t)data->data_size);
        emit_number(flags);
        emit_number(runs);
        for (const runlist_element *run = data->rl; run->length; run++) {
            check(run->vcn >= 0 && run->lcn >= -1 && run->length > 0, "verify mapping pair");
            emit_number((uint64_t)run->vcn * volume->cluster_size);
            emit_number(run->lcn == -1 ? UINT64_MAX : (uint64_t)run->lcn * volume->cluster_size);
            emit_number((uint64_t)run->length * volume->cluster_size);
        }
        ntfs_attr_close(data);
        check(!ntfs_inode_close(inode), "close fixture inode");
    }
    check(!ntfs_umount(volume, false), "close read-only NTFS image");
}

static void emit_sectors(int fd)
{
    unsigned char bytes[65536];
    uint64_t total = 0;
    for (off_t cursor = 0; cursor < VOLUME_BYTES;) {
        off_t start = lseek(fd, cursor, SEEK_DATA);
        if (start < 0 && errno == ENXIO)
            break;
        check(start >= cursor && start < VOLUME_BYTES && !(start % 512), "locate allocated sectors");
        off_t end = lseek(fd, start, SEEK_HOLE);
        check(end > start && end <= VOLUME_BYTES && !(end % 512), "locate next hole");
        total += (uint64_t)(end - start);
        check(total <= 32 * MIB, "NTFS template must stay physically sparse");
        emit_number((uint64_t)start);
        emit_number((uint64_t)(end - start));
        while (start < end) {
            size_t count = end - start > (off_t)sizeof(bytes) ? sizeof(bytes) : (size_t)(end - start);
            check(pread(fd, bytes, count, start) == (ssize_t)count, "read allocated sectors");
            emit(bytes, count);
            start += (off_t)count;
        }
        cursor = end;
    }
    emit_number(VOLUME_BYTES);
    emit_number(0);
}

int main(void)
{
    struct stat info;
    int fd = open("volume.img", O_RDONLY | O_NOFOLLOW);
    check(fd >= 0 && !fstat(fd, &info) && S_ISREG(info.st_mode) && info.st_nlink == 1 &&
          info.st_size == VOLUME_BYTES, "expected a private sparse regular volume.img");
    populate();
    emit("TCINTFS1", 8);
    emit_number(VOLUME_BYTES);
    emit_layout();
    emit_sectors(fd);
    check(!close(fd) && !fflush(stdout), "flush template");
    return 0;
}
