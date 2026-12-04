#ifndef CLOUDOS_LAYERBOOT_H
#define CLOUDOS_LAYERBOOT_H

#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>

#define LAYER_NAME_MAX 255u
#define LAYER_MAX_CHAIN 8u
#define LAYER_CONFIG_MAX (11u + 44u + 5u + 7u + 2u * LAYER_NAME_MAX)
#define LAYER_PATH_MAX 4096u
#define LAYER_BLOCK_SIZE 512u

typedef struct {
    uint8_t volume[16];
    char dir[LAYER_NAME_MAX + 1];
    char image[LAYER_NAME_MAX + 1];
} layer_config;

typedef struct {
    size_t count;
    char names[LAYER_MAX_CHAIN][LAYER_NAME_MAX + 1];
} layer_chain;

bool layer_equal(const void *left, const void *right, size_t size);
bool layer_parse_config(const char *text, size_t size, layer_config *config);
bool layer_valid_paths(const layer_config *config);
bool layer_chain_push(layer_chain *chain, const char *name);
size_t layer_path_size(const uint8_t *path, size_t limit);
bool layer_gpt_path_matches(const uint8_t *path, size_t size, const uint8_t guid[16]);
bool layer_path_is_child(const uint8_t *parent, size_t parent_size, const uint8_t *child, size_t child_size);
bool layer_path_is_partition(const uint8_t *parent, size_t parent_size, const uint8_t *child, size_t child_size);
size_t layer_file_path(uint8_t *out, size_t limit, const uint8_t *path, size_t path_size, const char *name);
bool layer_is_efi_application(const uint8_t *image, size_t size);
bool layer_block_offset(uint64_t disk_size, uint64_t lba, size_t length, uint64_t *offset);

#endif
