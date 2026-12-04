#include "qcow2.h"

#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#define CHECK(condition)                                                       \
    do {                                                                       \
        if (!(condition)) {                                                    \
            fprintf(stderr, "%s:%d: %s\n", __func__, __LINE__, #condition);      \
            exit(EXIT_FAILURE);                                                \
        }                                                                      \
    } while (0)

#define CLUSTER_SIZE 512u
#define L2_COVERAGE (CLUSTER_SIZE * (CLUSTER_SIZE / 8))
#define REF_TABLE 1u
#define REF_BLOCK 2u
#define L1_TABLE 3u
#define FIRST_L2 4u
#define FIRST_DATA 5u
#define SECOND_DATA 6u
#define SECOND_L2 9u
#define IMAGE_CLUSTERS 10u
#define SECOND_REF_BLOCK 7u
#define HIGH_DATA 65u
#define WIDE_CLUSTER 65536u
#define WIDE_L2_OFFSET (UINT64_C(1) << 32)
#define WIDE_LAST_CLUSTER_BYTES 17u
#define COPIED (UINT64_C(1) << 63)
#define COMPRESSED (UINT64_C(1) << 62)
#define BACKING_FORMAT UINT32_C(0xe2792aca)
#define EXTERNAL_DATA UINT32_C(0x44415441)
#define ENCRYPTION_HEADER UINT32_C(0x0537be77)

struct fixture {
    unsigned char bytes[(HIGH_DATA + 1) * CLUSTER_SIZE];
    uint64_t file_size;
    unsigned int cluster_size;
    unsigned int calls;
    int fail;
    uint64_t fail_offset;
};

struct wide_fixture {
    unsigned char metadata[6 * WIDE_CLUSTER];
    unsigned char mapping[WIDE_CLUSTER + WIDE_LAST_CLUSTER_BYTES];
    uint64_t file_size;
};

static void put_be(unsigned char *out, size_t len, uint64_t value)
{
    for (size_t index = len; index != 0; --index) {
        out[index - 1] = (unsigned char)value;
        value >>= 8;
    }
}

static unsigned int host_offset(const struct fixture *image, unsigned int cluster)
{
    return cluster * image->cluster_size;
}

static void put_refcount(struct fixture *image, unsigned int block, unsigned int index,
                         unsigned int order, unsigned int value)
{
    const unsigned int width = 1u << order;
    const unsigned int bit = index * width;
    unsigned char *entry = image->bytes + host_offset(image, block) + bit / 8;

    if (width < 8) {
        *entry |= (unsigned char)(value << (bit % 8));
    } else {
        put_be(entry, width / 8, value);
    }
}

static void set_refcount(struct fixture *image, unsigned int cluster)
{
    put_refcount(image, REF_BLOCK, cluster, 4, 1);
}

static void init_image(struct fixture *image, unsigned int version,
                       unsigned int cluster_bits, uint64_t virtual_size)
{
    uint64_t coverage;

    memset(image, 0, sizeof(*image));
    image->cluster_size = 1u << cluster_bits;
    image->file_size = host_offset(image, IMAGE_CLUSTERS);
    coverage = (uint64_t)image->cluster_size * (image->cluster_size / 8);

    put_be(image->bytes, 4, UINT32_C(0x514649fb));
    put_be(image->bytes + 4, 4, version);
    put_be(image->bytes + 20, 4, cluster_bits);
    put_be(image->bytes + 24, 8, virtual_size);
    put_be(image->bytes + 36, 4, (virtual_size + coverage - 1) / coverage);
    put_be(image->bytes + 40, 8, host_offset(image, L1_TABLE));
    put_be(image->bytes + 48, 8, host_offset(image, REF_TABLE));
    put_be(image->bytes + 56, 4, 1);
    if (version == 3) {
        put_be(image->bytes + 96, 4, 4);
        put_be(image->bytes + 100, 4, 104);
    }

    put_be(image->bytes + host_offset(image, REF_TABLE), 8, host_offset(image, REF_BLOCK));
    for (unsigned int cluster = 0; cluster <= L1_TABLE; ++cluster) {
        set_refcount(image, cluster);
    }
}

static void set_l1(struct fixture *image, unsigned int index, uint64_t entry)
{
    put_be(image->bytes + host_offset(image, L1_TABLE) + index * 8, 8, entry);
}

static void set_l2(struct fixture *image, unsigned int table,
                   unsigned int index, uint64_t entry)
{
    put_be(image->bytes + host_offset(image, table) + index * 8, 8, entry);
}

static void use_l2(struct fixture *image, unsigned int index, unsigned int table)
{
    set_refcount(image, table);
    set_l1(image, index, COPIED | host_offset(image, table));
}

static void map_data(struct fixture *image, unsigned int table,
                     unsigned int index, unsigned int cluster, unsigned char value)
{
    set_refcount(image, cluster);
    set_l2(image, table, index, COPIED | host_offset(image, cluster));
    memset(image->bytes + host_offset(image, cluster), value, image->cluster_size);
}

static void set_extension(struct fixture *image, unsigned int offset, uint32_t type,
                          const char *data, size_t len)
{
    put_be(image->bytes + offset, 4, type);
    put_be(image->bytes + offset + 4, 4, len);
    memcpy(image->bytes + offset + 8, data, len);
}

static void set_backing(struct fixture *image, unsigned int offset, const char *name, size_t len)
{
    put_be(image->bytes + 8, 8, offset);
    put_be(image->bytes + 16, 4, len);
    memcpy(image->bytes + offset, name, len);
}

static int fixture_fetch(void *ctx, uint64_t offset, void *out, size_t len)
{
    struct fixture *image = ctx;

    CHECK(offset <= image->file_size && len <= image->file_size - offset);
    CHECK(offset <= sizeof(image->bytes) && len <= sizeof(image->bytes) - offset);
    ++image->calls;
    if (image->fail && offset <= image->fail_offset && image->fail_offset - offset < len) {
        return 1;
    }
    memcpy(out, image->bytes + (size_t)offset, len);
    return 0;
}

static int open_fixture(cq_disk *disk, struct fixture *image)
{
    return cq_open(disk, fixture_fetch, image, image->file_size);
}

static void expect_bytes(const unsigned char *bytes, size_t len, unsigned char value)
{
    for (size_t index = 0; index < len; ++index) {
        CHECK(bytes[index] == value);
    }
}

static void reads_v2_across_two_l2_tables(void)
{
    struct fixture image;
    cq_disk disk;
    unsigned char out[10];

    init_image(&image, 2, 9, L2_COVERAGE + CLUSTER_SIZE);
    use_l2(&image, 0, FIRST_L2);
    use_l2(&image, 1, SECOND_L2);
    map_data(&image, FIRST_L2, CLUSTER_SIZE / 8 - 1, FIRST_DATA, 0xa5);
    map_data(&image, SECOND_L2, 0, SECOND_DATA, 0x6b);

    CHECK(open_fixture(&disk, &image) == 0);
    CHECK(disk.virtual_size == L2_COVERAGE + CLUSTER_SIZE);
    CHECK(disk.backing_name[0] == '\0' && disk.parent == NULL);
    CHECK(cq_read(&disk, L2_COVERAGE - 3, out, sizeof(out)) == 0);
    expect_bytes(out, 3, 0xa5);
    expect_bytes(out + 3, 7, 0x6b);
}

static void reads_v3_allocated_data_and_sparse_tail(void)
{
    struct fixture image;
    cq_disk disk;
    unsigned char out[12];

    init_image(&image, 3, 9, CLUSTER_SIZE + 7);
    use_l2(&image, 0, FIRST_L2);
    map_data(&image, FIRST_L2, 0, FIRST_DATA, 0x26);

    CHECK(open_fixture(&disk, &image) == 0);
    CHECK(cq_read(&disk, CLUSTER_SIZE - 5, out, sizeof(out)) == 0);
    expect_bytes(out, 5, 0x26);
    expect_bytes(out + 5, 7, 0);
    CHECK(cq_read(&disk, disk.virtual_size, NULL, 0) == 0);
    CHECK(cq_read(&disk, disk.virtual_size + 1, NULL, 0) != 0);
    CHECK(cq_read(&disk, disk.virtual_size - 1, out, 2) != 0);
    CHECK(cq_read(&disk, UINT64_MAX - 1, out, sizeof(out)) != 0);
    CHECK(cq_read(&disk, 0, NULL, 1) != 0);
}

static void accepts_sparse_image_ending_after_l1_entries(void)
{
    struct fixture image;
    cq_disk disk;
    unsigned char out = 0xff;

    init_image(&image, 3, 9, CLUSTER_SIZE);
    image.file_size = host_offset(&image, L1_TABLE) + 8;
    CHECK(open_fixture(&disk, &image) == 0);
    CHECK(cq_read(&disk, 0, &out, 1) == 0 && out == 0);
}

static void rejects_unsupported_and_invalid_headers(void)
{
    static const struct {
        size_t offset;
        size_t len;
        uint64_t value;
    } bad_headers[] = {
        {0, 4, 0},
        {4, 4, 1},
        {4, 4, 4},
        {20, 4, 8},
        {20, 4, 22},
        {24, 8, 0},
        {24, 8, UINT64_MAX},
        {32, 4, 1},
        {32, 4, 2},
        {36, 4, 0},
        {40, 8, 0},
        {40, 8, L1_TABLE * CLUSTER_SIZE + 8},
        {40, 8, REF_TABLE * CLUSTER_SIZE},
        {40, 8, IMAGE_CLUSTERS * CLUSTER_SIZE},
        {40, 8, UINT64_MAX - (CLUSTER_SIZE - 1)},
        {48, 8, 0},
        {48, 8, REF_TABLE * CLUSTER_SIZE + 8},
        {48, 8, IMAGE_CLUSTERS * CLUSTER_SIZE},
        {56, 4, 0},
        {56, 4, UINT32_MAX},
        {60, 4, 1},
        {64, 8, FIRST_DATA * CLUSTER_SIZE},
        {72, 8, UINT64_C(1) << 0},
        {72, 8, UINT64_C(1) << 1},
        {72, 8, UINT64_C(1) << 2},
        {72, 8, UINT64_C(1) << 3},
        {72, 8, UINT64_C(1) << 4},
        {72, 8, UINT64_C(1) << 63},
        {88, 8, UINT64_C(1) << 1},
        {96, 4, 7},
        {100, 4, 96},
        {100, 4, 108},
        {100, 4, CLUSTER_SIZE + 8},
    };
    struct fixture image;
    cq_disk disk;

    for (size_t index = 0; index < sizeof(bad_headers) / sizeof(bad_headers[0]); ++index) {
        init_image(&image, 3, 9, CLUSTER_SIZE);
        put_be(image.bytes + bad_headers[index].offset, bad_headers[index].len,
               bad_headers[index].value);
        CHECK(open_fixture(&disk, &image) != 0);
    }
    init_image(&image, 3, 9, CLUSTER_SIZE);
    image.file_size = host_offset(&image, L1_TABLE) + 7;
    CHECK(open_fixture(&disk, &image) != 0);
    image.file_size = 71;
    image.calls = 0;
    CHECK(open_fixture(&disk, &image) != 0 && image.calls == 0);
    CHECK(cq_open(NULL, fixture_fetch, &image, image.file_size) != 0);
    CHECK(cq_open(&disk, NULL, &image, image.file_size) != 0);
}

static void rejects_out_of_bounds_and_malformed_mapping_entries(void)
{
    const uint64_t bad_l1[] = {
        COPIED, COPIED | 1, COPIED | (UINT64_C(1) << 56), COMPRESSED,
        IMAGE_CLUSTERS * CLUSTER_SIZE, REF_TABLE * CLUSTER_SIZE, L1_TABLE * CLUSTER_SIZE,
    };
    const uint64_t bad_l2[] = {
        COPIED, COPIED | 1, COMPRESSED | FIRST_DATA * CLUSTER_SIZE,
        UINT64_C(1) << 56, FIRST_DATA * CLUSTER_SIZE | 2,
        IMAGE_CLUSTERS * CLUSTER_SIZE, IMAGE_CLUSTERS * CLUSTER_SIZE | 1,
        L1_TABLE * CLUSTER_SIZE, FIRST_L2 * CLUSTER_SIZE,
    };
    struct fixture image;
    cq_disk disk;
    unsigned char out;

    for (size_t index = 0; index < sizeof(bad_l1) / sizeof(bad_l1[0]); ++index) {
        init_image(&image, 3, 9, CLUSTER_SIZE);
        set_l1(&image, 0, bad_l1[index]);
        CHECK(open_fixture(&disk, &image) == 0);
        CHECK(cq_read(&disk, 0, &out, 1) != 0);
    }
    for (size_t index = 0; index < sizeof(bad_l2) / sizeof(bad_l2[0]); ++index) {
        init_image(&image, 3, 9, CLUSTER_SIZE);
        use_l2(&image, 0, FIRST_L2);
        set_l2(&image, FIRST_L2, 0, bad_l2[index]);
        CHECK(open_fixture(&disk, &image) == 0);
        CHECK(cq_read(&disk, 0, &out, 1) != 0);
    }
    init_image(&image, 2, 9, CLUSTER_SIZE);
    use_l2(&image, 0, FIRST_L2);
    set_l2(&image, FIRST_L2, 0, 1);
    CHECK(open_fixture(&disk, &image) == 0);
    CHECK(cq_read(&disk, 0, &out, 1) != 0);
}

static void propagates_callback_failure_and_invalidates_failed_open(void)
{
    struct fixture image;
    cq_disk disk;
    unsigned char out;

    init_image(&image, 3, 9, CLUSTER_SIZE);
    use_l2(&image, 0, FIRST_L2);
    map_data(&image, FIRST_L2, 0, FIRST_DATA, 0x55);
    CHECK(open_fixture(&disk, &image) == 0);
    image.fail = 1;
    image.fail_offset = host_offset(&image, L1_TABLE);
    CHECK(cq_read(&disk, 0, &out, 1) != 0);
    image.fail_offset = host_offset(&image, FIRST_L2);
    CHECK(cq_read(&disk, 0, &out, 1) != 0);
    image.fail_offset = host_offset(&image, FIRST_DATA);
    CHECK(cq_read(&disk, 0, &out, 1) != 0);
    image.fail_offset = 0;
    CHECK(open_fixture(&disk, &image) != 0);
    image.fail = 0;
    CHECK(cq_read(&disk, 0, &out, 1) != 0);
}

static void reads_parent_holes_but_keeps_explicit_zero_clusters(void)
{
    struct fixture child_image, parent_image;
    cq_disk child, parent;
    unsigned char out[2 * CLUSTER_SIZE + 8];

    init_image(&child_image, 3, 9, 4 * CLUSTER_SIZE);
    set_extension(&child_image, 104, BACKING_FORMAT, "qcow2", 5);
    set_backing(&child_image, 128, "base.qcow2", 10);
    use_l2(&child_image, 0, FIRST_L2);
    set_l2(&child_image, FIRST_L2, 1, 1);
    map_data(&child_image, FIRST_L2, 2, SECOND_DATA, 0xf4);
    set_l2(&child_image, FIRST_L2, 2, COPIED | host_offset(&child_image, SECOND_DATA) | 1);
    map_data(&child_image, FIRST_L2, 3, FIRST_DATA, 0x3a);
    child_image.fail = 1;
    child_image.fail_offset = host_offset(&child_image, SECOND_DATA);

    init_image(&parent_image, 2, 10, 4 * CLUSTER_SIZE);
    use_l2(&parent_image, 0, FIRST_L2);
    map_data(&parent_image, FIRST_L2, 0, FIRST_DATA, 0x14);
    map_data(&parent_image, FIRST_L2, 1, SECOND_DATA, 0xe3);

    CHECK(open_fixture(&child, &child_image) == 0);
    CHECK(strcmp(child.backing_name, "base.qcow2") == 0 && child.parent == NULL);
    CHECK(open_fixture(&parent, &parent_image) == 0);
    child.parent = &parent;
    CHECK(cq_read(&child, CLUSTER_SIZE - 3, out, sizeof(out)) == 0);
    expect_bytes(out, 3, 0x14);
    expect_bytes(out + 3, 2 * CLUSTER_SIZE, 0);
    expect_bytes(out + 3 + 2 * CLUSTER_SIZE, 5, 0x3a);
}

static void clips_reads_at_each_parent_cluster_and_virtual_eof(void)
{
    struct fixture child_image, parent_image, root_image;
    cq_disk child, parent, root;
    unsigned char out[9];

    init_image(&child_image, 2, 10, 2 * CLUSTER_SIZE);
    set_backing(&child_image, 72, "parent.qcow2", 12);
    init_image(&parent_image, 3, 9, CLUSTER_SIZE + 3);
    set_backing(&parent_image, 104, "root.qcow2", 10);
    use_l2(&parent_image, 0, FIRST_L2);
    map_data(&parent_image, FIRST_L2, 1, FIRST_DATA, 0x78);
    init_image(&root_image, 3, 9, 2 * CLUSTER_SIZE);
    use_l2(&root_image, 0, FIRST_L2);
    map_data(&root_image, FIRST_L2, 0, FIRST_DATA, 0x67);
    map_data(&root_image, FIRST_L2, 1, SECOND_DATA, 0x56);

    CHECK(open_fixture(&child, &child_image) == 0);
    CHECK(open_fixture(&parent, &parent_image) == 0);
    CHECK(open_fixture(&root, &root_image) == 0);
    child.parent = &parent;
    parent.parent = &root;
    CHECK(cq_read(&child, CLUSTER_SIZE - 2, out, sizeof(out)) == 0);
    expect_bytes(out, 2, 0x67);
    expect_bytes(out + 2, 3, 0x78);
    expect_bytes(out + 5, 4, 0);
}

static void accepts_bounded_chain_and_rejects_bad_links_before_io(void)
{
    struct fixture images[CQ_MAX_CHAIN_DEPTH + 1];
    cq_disk disks[CQ_MAX_CHAIN_DEPTH + 1];
    cq_disk unopened = {0};
    const size_t root = CQ_MAX_CHAIN_DEPTH;
    unsigned char out;
    unsigned int calls;

    for (size_t layer = 0; layer <= root; ++layer) {
        init_image(&images[layer], 3, 9, CLUSTER_SIZE);
        if (layer != root) {
            set_backing(&images[layer], 104, "parent.qcow2", 12);
        }
        CHECK(open_fixture(&disks[layer], &images[layer]) == 0);
    }

    calls = images[0].calls;
    CHECK(cq_read(&disks[0], 0, &out, 1) != 0 && images[0].calls == calls);
    disks[0].parent = &unopened;
    CHECK(cq_read(&disks[0], 0, &out, 1) != 0 && images[0].calls == calls);
    disks[0].parent = &disks[0];
    CHECK(cq_read(&disks[0], 0, &out, 1) != 0 && images[0].calls == calls);
    disks[0].parent = &disks[1];
    disks[1].parent = &disks[0];
    CHECK(cq_read(&disks[0], 0, &out, 1) != 0 && images[0].calls == calls);

    for (size_t layer = 0; layer < root; ++layer) {
        disks[layer].parent = &disks[layer + 1];
    }
    CHECK(cq_read(&disks[1], 0, &out, 1) == 0 && out == 0);
    CHECK(cq_read(&disks[0], 0, &out, 1) != 0 && images[0].calls == calls);
    disks[root].parent = &disks[0];
    CHECK(cq_read(&disks[root], 0, &out, 1) != 0);
    CHECK(open_fixture(&disks[1], &images[1]) == 0 && disks[1].parent == NULL);
}

static void accepts_optional_extensions_and_maximum_basename(void)
{
    struct fixture image;
    cq_disk disk;
    char name[255];

    memset(name, 'q', sizeof(name));
    init_image(&image, 3, 9, CLUSTER_SIZE);
    put_be(image.bytes + 80, 8, (UINT64_C(1) << 63) | 1);
    put_be(image.bytes + 88, 8, UINT64_C(1) << 63);
    put_be(image.bytes + 100, 4, 112);
    set_extension(&image, 112, UINT32_C(0x10203040), "abc", 3);
    image.bytes[127] = 0x77;
    set_extension(&image, 128, BACKING_FORMAT, "qcow2", 5);
    set_backing(&image, 152, name, sizeof(name));
    CHECK(open_fixture(&disk, &image) == 0);
    CHECK(memcmp(disk.backing_name, name, sizeof(name)) == 0 && disk.backing_name[255] == '\0');

    init_image(&image, 2, 9, CLUSTER_SIZE);
    set_extension(&image, 72, BACKING_FORMAT, "qcow2", 5);
    set_backing(&image, 96, "base-1.2.qcow2", 14);
    CHECK(open_fixture(&disk, &image) == 0);
    CHECK(strcmp(disk.backing_name, "base-1.2.qcow2") == 0);

    init_image(&image, 3, 9, CLUSTER_SIZE);
    put_be(image.bytes + 16, 4, UINT32_MAX);
    CHECK(open_fixture(&disk, &image) == 0 && disk.backing_name[0] == '\0');
}

static void rejects_unsafe_basename_and_invalid_backing_extents(void)
{
    const char *const bad_names[] = {
        "", ".", "..", "../base.qcow2", "/base.qcow2", "dir/base.qcow2", "dir\\base.qcow2",
        "C:base.qcow2", "https:base.qcow2", "base*", "base?", "base.qcow2.", "ba se", "base\n",
    };
    struct fixture image;
    cq_disk disk;
    char long_name[256];

    init_image(&image, 3, 9, CLUSTER_SIZE);
    for (size_t index = 0; index < sizeof(bad_names) / sizeof(bad_names[0]); ++index) {
        set_backing(&image, 104, bad_names[index], strlen(bad_names[index]));
        CHECK(open_fixture(&disk, &image) != 0);
    }
    set_backing(&image, 104, "base\0suffix", 11);
    CHECK(open_fixture(&disk, &image) != 0);
    memset(long_name, 'a', sizeof(long_name));
    set_backing(&image, 104, long_name, sizeof(long_name));
    CHECK(open_fixture(&disk, &image) != 0);
    set_backing(&image, CLUSTER_SIZE - 4, "base.qcow2", 10);
    CHECK(open_fixture(&disk, &image) != 0);
    put_be(image.bytes + 8, 8, 103);
    CHECK(open_fixture(&disk, &image) != 0);
    put_be(image.bytes + 8, 8, UINT64_MAX - 3);
    CHECK(open_fixture(&disk, &image) != 0);
}

static void rejects_bad_backing_format_and_malformed_extensions(void)
{
    struct fixture image;
    cq_disk disk;

    init_image(&image, 3, 9, CLUSTER_SIZE);
    set_backing(&image, 144, "base.qcow2", 10);
    set_extension(&image, 104, BACKING_FORMAT, "raw", 3);
    CHECK(open_fixture(&disk, &image) != 0);
    set_extension(&image, 104, BACKING_FORMAT, "qcow2\0", 6);
    CHECK(open_fixture(&disk, &image) != 0);
    set_extension(&image, 104, BACKING_FORMAT, "qcow2", 5);
    set_extension(&image, 120, BACKING_FORMAT, "qcow2", 5);
    CHECK(open_fixture(&disk, &image) != 0);
    put_be(image.bytes + 124, 4, UINT32_MAX);
    CHECK(open_fixture(&disk, &image) != 0);
    put_be(image.bytes + 8, 8, 117);
    CHECK(open_fixture(&disk, &image) != 0);

    init_image(&image, 3, 9, CLUSTER_SIZE);
    set_extension(&image, 104, BACKING_FORMAT, "qcow2", 5);
    CHECK(open_fixture(&disk, &image) != 0);
    set_extension(&image, 104, EXTERNAL_DATA, "external", 8);
    CHECK(open_fixture(&disk, &image) != 0);
    set_extension(&image, 104, ENCRYPTION_HEADER, "", 0);
    CHECK(open_fixture(&disk, &image) != 0);
    set_extension(&image, 104, 0, "x", 1);
    CHECK(open_fixture(&disk, &image) != 0);

    init_image(&image, 3, 9, CLUSTER_SIZE);
    put_be(image.bytes + 100, 4, 112);
    image.bytes[104] = 1;
    CHECK(open_fixture(&disk, &image) != 0);
    image.bytes[104] = 0;
    put_be(image.bytes + 88, 8, 1);
    CHECK(open_fixture(&disk, &image) != 0);
}

static void rejects_corrupt_refcounts_for_header_and_accessed_mappings(void)
{
    const uint64_t bad_blocks[] = {
        0, REF_BLOCK * CLUSTER_SIZE + 1, REF_TABLE * CLUSTER_SIZE, L1_TABLE * CLUSTER_SIZE,
        IMAGE_CLUSTERS * CLUSTER_SIZE, UINT64_MAX - (CLUSTER_SIZE - 1),
    };
    struct fixture image;
    cq_disk disk;
    unsigned char out;

    init_image(&image, 3, 9, CLUSTER_SIZE);
    for (size_t index = 0; index < sizeof(bad_blocks) / sizeof(bad_blocks[0]); ++index) {
        put_be(image.bytes + host_offset(&image, REF_TABLE), 8, bad_blocks[index]);
        CHECK(open_fixture(&disk, &image) != 0);
    }
    init_image(&image, 3, 9, CLUSTER_SIZE);
    put_be(image.bytes + host_offset(&image, REF_BLOCK), 2, 0);
    CHECK(open_fixture(&disk, &image) != 0);

    init_image(&image, 3, 9, CLUSTER_SIZE);
    set_l1(&image, 0, COPIED | host_offset(&image, FIRST_L2));
    CHECK(open_fixture(&disk, &image) == 0);
    CHECK(cq_read(&disk, 0, &out, 1) != 0);
    use_l2(&image, 0, FIRST_L2);
    set_l2(&image, FIRST_L2, 0, COPIED | host_offset(&image, FIRST_DATA));
    CHECK(cq_read(&disk, 0, &out, 1) != 0);
    set_l2(&image, FIRST_L2, 0, COPIED | host_offset(&image, REF_BLOCK));
    CHECK(cq_read(&disk, 0, &out, 1) != 0);
    set_l1(&image, 0, COPIED | host_offset(&image, REF_BLOCK));
    CHECK(cq_read(&disk, CLUSTER_SIZE - 1, &out, 1) != 0);
}

static void reads_data_with_each_refcount_width(void)
{
    struct fixture image;
    cq_disk disk;
    unsigned char out;

    for (unsigned int order = 0; order <= 6; ++order) {
        init_image(&image, 3, 9, CLUSTER_SIZE);
        use_l2(&image, 0, FIRST_L2);
        map_data(&image, FIRST_L2, 0, SECOND_DATA, 0x86);
        put_be(image.bytes + 96, 4, order);
        memset(image.bytes + host_offset(&image, REF_BLOCK), 0, CLUSTER_SIZE);
        for (unsigned int cluster = 0; cluster <= FIRST_L2; ++cluster) {
            put_refcount(&image, REF_BLOCK, cluster, order, 1);
        }
        put_refcount(&image, REF_BLOCK, SECOND_DATA, order, 1);
        CHECK(open_fixture(&disk, &image) == 0);
        CHECK(cq_read(&disk, 0, &out, 1) == 0 && out == 0x86);
        set_l2(&image, FIRST_L2, 0, COPIED | host_offset(&image, FIRST_DATA));
        CHECK(cq_read(&disk, 0, &out, 1) != 0);
    }
}

static void validates_copied_flag_and_refcount_block_consistency(void)
{
    struct fixture image;
    cq_disk disk;
    unsigned char out;

    init_image(&image, 3, 9, CLUSTER_SIZE);
    image.file_size = host_offset(&image, HIGH_DATA + 1);
    put_be(image.bytes + 96, 4, 6);
    put_be(image.bytes + host_offset(&image, REF_TABLE) + 8, 8, host_offset(&image, HIGH_DATA));
    memset(image.bytes + host_offset(&image, REF_BLOCK), 0, CLUSTER_SIZE);
    for (unsigned int cluster = 0; cluster <= FIRST_DATA; ++cluster) {
        put_refcount(&image, REF_BLOCK, cluster, 6, 1);
    }
    put_refcount(&image, REF_BLOCK, SECOND_REF_BLOCK, 6, 1);
    put_refcount(&image, HIGH_DATA, HIGH_DATA - CLUSTER_SIZE / 8, 6, 1);
    set_l1(&image, 0, COPIED | host_offset(&image, FIRST_L2));
    set_l2(&image, FIRST_L2, 0, COPIED | host_offset(&image, FIRST_DATA));

    put_be(image.bytes + host_offset(&image, REF_BLOCK) + FIRST_L2 * 8, 8, 2);
    CHECK(open_fixture(&disk, &image) == 0);
    CHECK(cq_read(&disk, 0, &out, 1) != 0);
    set_l1(&image, 0, host_offset(&image, FIRST_L2));
    CHECK(cq_read(&disk, 0, &out, 1) == 0 && out == 0);

    set_l2(&image, FIRST_L2, 0, COPIED | host_offset(&image, HIGH_DATA));
    CHECK(cq_read(&disk, 0, &out, 1) != 0);
    put_be(image.bytes + host_offset(&image, REF_TABLE) + 8, 8, host_offset(&image, SECOND_REF_BLOCK));
    put_refcount(&image, SECOND_REF_BLOCK, HIGH_DATA - CLUSTER_SIZE / 8, 6, 1);
    CHECK(cq_read(&disk, 0, &out, 1) == 0 && out == 0);
    put_be(image.bytes + host_offset(&image, REF_BLOCK) + SECOND_REF_BLOCK * 8, 8, 0);
    CHECK(cq_read(&disk, 0, &out, 1) != 0);
}

static void validates_second_refcount_block_on_demand(void)
{
    struct fixture image;
    cq_disk disk;
    unsigned char out;

    init_image(&image, 3, 9, CLUSTER_SIZE);
    image.file_size = host_offset(&image, HIGH_DATA + 1);
    use_l2(&image, 0, FIRST_L2);
    set_l2(&image, FIRST_L2, 0, COPIED | host_offset(&image, HIGH_DATA));
    image.bytes[host_offset(&image, HIGH_DATA)] = 0x4e;
    put_be(image.bytes + 96, 4, 6);
    memset(image.bytes + host_offset(&image, REF_BLOCK), 0, CLUSTER_SIZE);
    for (unsigned int cluster = 0; cluster <= FIRST_L2; ++cluster) {
        put_refcount(&image, REF_BLOCK, cluster, 6, 1);
    }
    put_refcount(&image, REF_BLOCK, SECOND_REF_BLOCK, 6, 1);
    put_refcount(&image, SECOND_REF_BLOCK, HIGH_DATA - CLUSTER_SIZE / 8, 6, 1);

    CHECK(open_fixture(&disk, &image) == 0);
    CHECK(cq_read(&disk, 0, &out, 1) != 0);
    put_be(image.bytes + host_offset(&image, REF_TABLE) + 8, 8, image.file_size);
    CHECK(cq_read(&disk, 0, &out, 1) != 0);
    put_be(image.bytes + host_offset(&image, REF_TABLE) + 8, 8, host_offset(&image, SECOND_REF_BLOCK));
    CHECK(cq_read(&disk, 0, &out, 1) == 0 && out == 0x4e);
}

static int wide_fetch(void *ctx, uint64_t offset, void *out, size_t len)
{
    const struct wide_fixture *image = ctx;

    CHECK(offset <= image->file_size && len <= image->file_size - offset);
    if (offset <= sizeof(image->metadata) && len <= sizeof(image->metadata) - offset) {
        memcpy(out, image->metadata + (size_t)offset, len);
        return 0;
    }
    if (offset >= WIDE_L2_OFFSET) {
        uint64_t relative = offset - WIDE_L2_OFFSET;

        if (relative <= sizeof(image->mapping) && len <= sizeof(image->mapping) - relative) {
            memcpy(out, image->mapping + (size_t)relative, len);
            return 0;
        }
    }
    return -1;
}

static void reads_64k_clusters_at_64_bit_offsets_and_partial_last_cluster(void)
{
    static struct wide_fixture image;
    cq_disk disk;
    unsigned char out[3 + WIDE_LAST_CLUSTER_BYTES];
    const unsigned int high_refblock = 5 * WIDE_CLUSTER;

    put_be(image.metadata, 4, UINT32_C(0x514649fb));
    put_be(image.metadata + 4, 4, 3);
    put_be(image.metadata + 20, 4, 16);
    put_be(image.metadata + 24, 8, WIDE_CLUSTER + WIDE_LAST_CLUSTER_BYTES);
    put_be(image.metadata + 36, 4, 1);
    put_be(image.metadata + 40, 8, L1_TABLE * WIDE_CLUSTER);
    put_be(image.metadata + 48, 8, REF_TABLE * WIDE_CLUSTER);
    put_be(image.metadata + 56, 4, 1);
    put_be(image.metadata + 96, 4, 4);
    put_be(image.metadata + 100, 4, 104);
    put_be(image.metadata + REF_TABLE * WIDE_CLUSTER, 8, REF_BLOCK * WIDE_CLUSTER);
    put_be(image.metadata + REF_TABLE * WIDE_CLUSTER + 16, 8, high_refblock);
    for (unsigned int cluster = 0; cluster <= L1_TABLE; ++cluster) {
        put_be(image.metadata + REF_BLOCK * WIDE_CLUSTER + cluster * 2, 2, 1);
    }
    put_be(image.metadata + REF_BLOCK * WIDE_CLUSTER + 10, 2, 1);
    put_be(image.metadata + high_refblock, 2, 1);
    put_be(image.metadata + high_refblock + 2, 2, 1);
    put_be(image.metadata + L1_TABLE * WIDE_CLUSTER, 8, COPIED | WIDE_L2_OFFSET);
    put_be(image.mapping + 8, 8, COPIED | (WIDE_L2_OFFSET + WIDE_CLUSTER));
    memset(image.mapping + WIDE_CLUSTER, 0xac, WIDE_LAST_CLUSTER_BYTES);

    image.file_size = WIDE_L2_OFFSET + sizeof(image.mapping);
    CHECK(cq_open(&disk, wide_fetch, &image, image.file_size) == 0);
    CHECK(cq_read(&disk, WIDE_CLUSTER - 3, out, sizeof(out)) == 0);
    expect_bytes(out, 3, 0);
    expect_bytes(out + 3, WIDE_LAST_CLUSTER_BYTES, 0xac);

    --image.file_size;
    CHECK(cq_open(&disk, wide_fetch, &image, image.file_size) == 0);
    CHECK(cq_read(&disk, WIDE_CLUSTER, out, 1) != 0);
    image.file_size = WIDE_L2_OFFSET + 16;
    CHECK(cq_open(&disk, wide_fetch, &image, image.file_size) == 0);
    CHECK(cq_read(&disk, 0, out, 1) != 0);
}

int main(void)
{
    static void (*const tests[])(void) = {
        reads_v2_across_two_l2_tables,
        reads_v3_allocated_data_and_sparse_tail,
        accepts_sparse_image_ending_after_l1_entries,
        rejects_unsupported_and_invalid_headers,
        rejects_out_of_bounds_and_malformed_mapping_entries,
        propagates_callback_failure_and_invalidates_failed_open,
        reads_parent_holes_but_keeps_explicit_zero_clusters,
        clips_reads_at_each_parent_cluster_and_virtual_eof,
        accepts_bounded_chain_and_rejects_bad_links_before_io,
        accepts_optional_extensions_and_maximum_basename,
        rejects_unsafe_basename_and_invalid_backing_extents,
        rejects_bad_backing_format_and_malformed_extensions,
        rejects_corrupt_refcounts_for_header_and_accessed_mappings,
        reads_data_with_each_refcount_width,
        validates_copied_flag_and_refcount_block_consistency,
        validates_second_refcount_block_on_demand,
        reads_64k_clusters_at_64_bit_offsets_and_partial_last_cluster,
    };
    const size_t count = sizeof(tests) / sizeof(tests[0]);

    for (size_t index = 0; index < count; ++index) {
        tests[index]();
    }
    printf("%zu qcow2 host tests passed\n", count);
    return 0;
}
