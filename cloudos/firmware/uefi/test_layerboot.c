#include "layerboot.h"

#include <assert.h>
#include <stdio.h>
#include <string.h>

static const char good_config[] = "protocol=1\n"
    "volume=12345678-9abc-dEf0-1234-56789abcdef0\n"
    "dir=\\images\\lab_1\n"
    "image=active-1.qcow2\n";
static const uint8_t partition_guid[16] = {
    0x78, 0x56, 0x34, 0x12, 0xbc, 0x9a, 0xf0, 0xde,
    0x12, 0x34, 0x56, 0x78, 0x9a, 0xbc, 0xde, 0xf0
};

static bool config_with_paths(const char *dir, const char *image)
{
    char text[1024];
    layer_config config;
    int size = snprintf(text, sizeof(text), "protocol=1\n"
        "volume=12345678-9abc-def0-1234-56789abcdef0\ndir=%s\nimage=%s\n", dir, image);
    assert(size > 0 && (size_t)size < sizeof(text));
    return layer_parse_config(text, (size_t)size, &config);
}

static void test_config(void)
{
    layer_config config;
    assert(layer_parse_config(good_config, sizeof(good_config) - 1, &config));
    assert(memcmp(config.volume, partition_guid, sizeof(partition_guid)) == 0);
    assert(strcmp(config.dir, "\\images\\lab_1") == 0);
    assert(strcmp(config.image, "active-1.qcow2") == 0);
    assert(!layer_parse_config(good_config, sizeof(good_config), &config));
    assert(!layer_parse_config(good_config, sizeof(good_config) - 2, &config));

    const char *bad_configs[] = {
        ("\xef\xbb\xbf" "protocol=1\nvolume=12345678-9abc-def0-1234-56789abcdef0\ndir=\\a\nimage=b\n"),
        "protocol=1\r\nvolume=12345678-9abc-def0-1234-56789abcdef0\ndir=\\a\nimage=b\n",
        "protocol=2\nvolume=12345678-9abc-def0-1234-56789abcdef0\ndir=\\a\nimage=b\n",
        "protocol=1\nvolume=12345678-9abc-def0-1234-56789abcdef0\ndir=\\a\nimage=b\n\n",
        "protocol=1\nvolume=12345678-9abc-def0-1234-56789abcdef0\ndir=\\a\ndir=\\b\nimage=b\n",
        "protocol=1\nvolume=12345678-9abc-def0-1234-56789abcdef0\nimage=b\ndir=\\a\n",
        "protocol=1\nvolume=00000000-0000-0000-0000-000000000000\ndir=\\a\nimage=b\n",
        "protocol=1\nvolume=12345678-9abc-def0-1234-56789abcdefg\ndir=\\a\nimage=b\n"
    };
    for (size_t index = 0; index < sizeof(bad_configs) / sizeof(bad_configs[0]); ++index) {
        assert(!layer_parse_config(bad_configs[index], strlen(bad_configs[index]), &config));
    }

    const char *bad_dirs[] = {"", "a", "\\", "\\\\a", "\\a\\", "\\a\\\\b", "\\a\\..\\b",
        "\\.\\b", "\\a.\\b", "\\a/b", "\\a:vol", "\\a b", "\\a\x7f", "\\\xc3\xa9"};
    for (size_t index = 0; index < sizeof(bad_dirs) / sizeof(bad_dirs[0]); ++index) {
        assert(!config_with_paths(bad_dirs[index], "base"));
    }
    const char *bad_images[] = {"", ".", "..", "base.", "a b", "a\\b", "a/b", "a:b", "?.qcow2",
        "a\r", "a\x01", "\xc3\xa9", "a~1.qcow2"};
    for (size_t index = 0; index < sizeof(bad_images) / sizeof(bad_images[0]); ++index) {
        assert(!config_with_paths("\\data", bad_images[index]));
    }
    assert(config_with_paths("\\.hidden\\a..b", "-file_1"));

    char dir[LAYER_NAME_MAX + 2];
    char name[LAYER_NAME_MAX + 2];
    memset(dir, 'a', sizeof(dir));
    memset(name, 'b', sizeof(name));
    dir[0] = '\\';
    dir[LAYER_NAME_MAX] = name[LAYER_NAME_MAX] = '\0';
    dir[LAYER_NAME_MAX + 1] = name[LAYER_NAME_MAX + 1] = '\0';
    assert(config_with_paths(dir, name));
    dir[LAYER_NAME_MAX] = 'a';
    assert(!config_with_paths(dir, "base"));
    name[LAYER_NAME_MAX] = 'b';
    assert(!config_with_paths("\\data", name));
}

static void test_chain(void)
{
    layer_chain chain = {0};
    assert(layer_chain_push(&chain, "Active.QCOW2"));
    assert(!layer_chain_push(&chain, "aCtive.qcow2"));
    assert(!layer_chain_push(&chain, "..\\escape.qcow2"));
    assert(!layer_chain_push(&chain, ""));
    char unterminated[LAYER_NAME_MAX + 1];
    memset(unterminated, 'a', sizeof(unterminated));
    assert(!layer_chain_push(&chain, unterminated));
    assert(chain.count == 1);
    for (unsigned index = 1; index < LAYER_MAX_CHAIN; ++index) {
        char name[32];
        snprintf(name, sizeof(name), "parent-%u.qcow2", index);
        assert(layer_chain_push(&chain, name));
    }
    assert(!layer_chain_push(&chain, "too-deep.qcow2"));
    assert(chain.count == LAYER_MAX_CHAIN);
}

static void test_device_paths(void)
{
    const uint8_t parent[] = {1, 4, 20, 0, 0x19, 0x35, 0x67, 0x89, 0, 0, 0, 0, 0, 0, 0, 0,
        0, 0, 0, 0, 0x7f, 0xff, 4, 0};
    uint8_t child[sizeof(parent) + 42] = {0};
    uint8_t *hd = child + sizeof(parent) - 4;
    memcpy(child, parent, sizeof(parent) - 4);
    hd[0] = 4;
    hd[1] = 1;
    hd[2] = 42;
    hd[4] = 1;
    hd[8] = 0x40;
    hd[16] = 0x80;
    memcpy(hd + 24, partition_guid, sizeof(partition_guid));
    hd[40] = hd[41] = 2;
    memcpy(hd + 42, parent + sizeof(parent) - 4, 4);

    assert(layer_path_size(child, sizeof(child)) == sizeof(child));
    assert(layer_path_size(child, sizeof(child) - 1) == 0);
    assert(layer_gpt_path_matches(child, sizeof(child), partition_guid));
    assert(layer_path_is_child(parent, sizeof(parent), child, sizeof(child)));
    assert(layer_path_is_partition(parent, sizeof(parent), child, sizeof(child)));
    assert(!layer_path_is_child(parent, sizeof(parent), parent, sizeof(parent)));
    assert(!layer_gpt_path_matches(hd, 46, partition_guid));

    child[4] ^= 1;
    assert(!layer_path_is_partition(parent, sizeof(parent), child, sizeof(child)));
    child[4] ^= 1;
    hd[24] ^= 1;
    assert(!layer_gpt_path_matches(child, sizeof(child), partition_guid));
    hd[24] ^= 1;
    hd[41] = 1;
    assert(!layer_gpt_path_matches(child, sizeof(child), partition_guid));
    assert(!layer_path_is_partition(parent, sizeof(parent), child, sizeof(child)));
    hd[40] = 1;
    assert(layer_path_is_partition(parent, sizeof(parent), child, sizeof(child)));
    hd[4] = 0;
    assert(!layer_path_is_partition(parent, sizeof(parent), child, sizeof(child)));
    hd[4] = 1;
    hd[43] = 1;
    assert(layer_path_size(child, sizeof(child)) == 0);
    hd[43] = 0xff;
    hd[2] = 2;
    assert(layer_path_size(child, sizeof(child)) == 0);
}

static void test_block_range(void)
{
    uint64_t offset = 0;
    assert(layer_block_offset(4096, 7, 512, &offset));
    assert(offset == 3584);
    assert(layer_block_offset(4096, 0, 4096, &offset));
    assert(offset == 0);
    assert(!layer_block_offset(4096, 7, 1024, &offset));
    assert(!layer_block_offset(4096, 8, 512, &offset));
    assert(!layer_block_offset(4096, UINT64_MAX, 512, &offset));
    assert(!layer_block_offset(4096, 0, 511, &offset));
    assert(!layer_block_offset(513, 0, 512, &offset));
}

static void test_boot_file_path(void)
{
    const uint8_t partition[] = {1, 4, 4, 0, 0x7f, 0xff, 4, 0};
    const char name[] = "\\EFI\\BOOT\\BOOTX64.EFI";
    const size_t prefix = sizeof(partition) - 4;
    const size_t node_size = 4 + 2 * sizeof(name);
    uint8_t full[sizeof(partition) + 4 + 2 * sizeof(name)];
    assert(layer_file_path(full, sizeof(full), partition, sizeof(partition), name) == sizeof(full));
    assert(memcmp(full, partition, prefix) == 0);
    assert(full[prefix] == 4 && full[prefix + 1] == 4 && full[prefix + 2] == node_size && full[prefix + 3] == 0);
    for (size_t index = 0; index < sizeof(name); ++index) {
        assert(full[prefix + 4 + index * 2] == (unsigned char)name[index]);
        assert(full[prefix + 5 + index * 2] == 0);
    }
    assert(layer_path_is_child(partition, sizeof(partition), full, sizeof(full)));
    assert(layer_file_path(full, sizeof(full) - 1, partition, sizeof(partition), name) == 0);
}

static void test_boot_image_type(void)
{
    uint8_t pe[160] = {0};
    pe[0] = 'M';
    pe[1] = 'Z';
    pe[60] = 64;
    pe[64] = 'P';
    pe[65] = 'E';
    pe[68] = 0x64;
    pe[69] = 0x86;
    pe[84] = 72;
    pe[86] = 2;
    pe[88] = 0x0b;
    pe[89] = 2;
    pe[156] = 10;
    assert(layer_is_efi_application(pe, sizeof(pe)));
    assert(!layer_is_efi_application(pe, sizeof(pe) - 1));
    pe[156] = 11;
    assert(!layer_is_efi_application(pe, sizeof(pe)));
    pe[156] = 10;
    pe[63] = 0xff;
    assert(!layer_is_efi_application(pe, sizeof(pe)));
}

int main(void)
{
    test_config();
    test_chain();
    test_device_paths();
    test_block_range();
    test_boot_file_path();
    test_boot_image_type();
    puts("layerboot host tests passed");
    return 0;
}
