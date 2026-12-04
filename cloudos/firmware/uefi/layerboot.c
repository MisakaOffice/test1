#include "layerboot.h"

bool layer_equal(const void *left, const void *right, size_t size)
{
    const uint8_t *first = left;
    const uint8_t *second = right;
    for (size_t index = 0; index < size; ++index) {
        if (first[index] != second[index]) {
            return false;
        }
    }
    return true;
}

static char lower_ascii(char byte)
{
    return byte >= 'A' && byte <= 'Z' ? (char)(byte + ('a' - 'A')) : byte;
}

static bool valid_name(const char *name, size_t size)
{
    if (size == 0 || size > LAYER_NAME_MAX || name[size - 1] == '.') {
        return false;
    }
    for (size_t index = 0; index < size; ++index) {
        char byte = lower_ascii(name[index]);
        if (!((byte >= 'a' && byte <= 'z') || (byte >= '0' && byte <= '9') ||
            byte == '_' || byte == '.' || byte == '-')) {
            return false;
        }
    }
    return true;
}

static bool valid_dir(const char *dir, size_t size)
{
    if (size < 2 || size > LAYER_NAME_MAX || dir[0] != '\\') {
        return false;
    }
    size_t start = 1;
    for (size_t index = start; index < size; ++index) {
        if (dir[index] == '\\') {
            if (!valid_name(dir + start, index - start)) {
                return false;
            }
            start = index + 1;
        }
    }
    return valid_name(dir + start, size - start);
}

static size_t bounded_name_size(const char *name)
{
    size_t size = 0;
    while (size <= LAYER_NAME_MAX && name[size] != '\0') {
        ++size;
    }
    return size;
}

bool layer_valid_paths(const layer_config *config)
{
    return valid_dir(config->dir, bounded_name_size(config->dir)) &&
        valid_name(config->image, bounded_name_size(config->image));
}

static int hex_digit(char byte)
{
    byte = lower_ascii(byte);
    if (byte >= '0' && byte <= '9') {
        return byte - '0';
    }
    return byte >= 'a' && byte <= 'f' ? byte - 'a' + 10 : -1;
}

static bool parse_guid(const char *text, size_t size, uint8_t guid[16])
{
    static const uint8_t order[16] = {3, 2, 1, 0, 5, 4, 7, 6, 8, 9, 10, 11, 12, 13, 14, 15};
    if (size != 36) {
        return false;
    }
    size_t pos = 0;
    uint8_t any = 0;
    for (size_t index = 0; index < sizeof(order); ++index) {
        if (index == 4 || index == 6 || index == 8 || index == 10) {
            if (text[pos++] != '-') {
                return false;
            }
        }
        int high = hex_digit(text[pos++]);
        int low = hex_digit(text[pos++]);
        if (high < 0 || low < 0) {
            return false;
        }
        uint8_t byte = (uint8_t)(high * 16 + low);
        guid[order[index]] = byte;
        any |= byte;
    }
    return any != 0;
}

static const char *read_line(const char **text, const char *end, const char *key, size_t key_size, size_t *size)
{
    if ((size_t)(end - *text) < key_size || !layer_equal(*text, key, key_size)) {
        return NULL;
    }
    const char *value = *text + key_size;
    for (const char *pos = value; pos != end; ++pos) {
        if (*pos == '\n') {
            *size = (size_t)(pos - value);
            *text = pos + 1;
            return value;
        }
    }
    return NULL;
}

static void copy_name(char *out, const char *name, size_t size)
{
    for (size_t index = 0; index < size; ++index) {
        out[index] = name[index];
    }
    out[size] = '\0';
}

bool layer_parse_config(const char *text, size_t size, layer_config *config)
{
    if (text == NULL || config == NULL || size > LAYER_CONFIG_MAX || size < sizeof("protocol=1\n") - 1 ||
        !layer_equal(text, "protocol=1\n", sizeof("protocol=1\n") - 1)) {
        return false;
    }
    const char *end = text + size;
    text += sizeof("protocol=1\n") - 1;
    size_t length;
    const char *volume = read_line(&text, end, "volume=", 7, &length);
    if (volume == NULL || !parse_guid(volume, length, config->volume)) {
        return false;
    }
    size_t dir_size;
    const char *dir = read_line(&text, end, "dir=", 4, &dir_size);
    if (dir == NULL || !valid_dir(dir, dir_size)) {
        return false;
    }
    const char *image = read_line(&text, end, "image=", 6, &length);
    if (image == NULL || text != end || !valid_name(image, length)) {
        return false;
    }
    copy_name(config->dir, dir, dir_size);
    copy_name(config->image, image, length);
    return true;
}

bool layer_chain_push(layer_chain *chain, const char *name)
{
    if (chain->count >= LAYER_MAX_CHAIN) {
        return false;
    }
    size_t size = bounded_name_size(name);
    if (!valid_name(name, size)) {
        return false;
    }
    for (size_t layer = 0; layer < chain->count; ++layer) {
        size_t index = 0;
        while (index < size && lower_ascii(chain->names[layer][index]) == lower_ascii(name[index])) {
            ++index;
        }
        if (index == size && chain->names[layer][index] == '\0') {
            return false;
        }
    }
    copy_name(chain->names[chain->count++], name, size);
    return true;
}

static size_t node_size(const uint8_t *node)
{
    return (size_t)node[2] | (size_t)node[3] << 8;
}

size_t layer_path_size(const uint8_t *path, size_t limit)
{
    if (path == NULL) {
        return 0;
    }
    for (size_t pos = 0; limit - pos >= 4;) {
        const uint8_t *node = path + pos;
        size_t size = node_size(node);
        if (size < 4 || size > limit - pos) {
            return 0;
        }
        pos += size;
        if (node[0] == 0x7f) {
            return node[1] == 0xff && size == 4 ? pos : 0;
        }
    }
    return 0;
}

static bool hard_drive(const uint8_t *node)
{
    if (node[0] != 4 || node[1] != 1 || node_size(node) != 42) {
        return false;
    }
    uint8_t number = 0;
    uint8_t length = 0;
    for (size_t index = 4; index < 8; ++index) {
        number |= node[index];
    }
    for (size_t index = 16; index < 24; ++index) {
        length |= node[index];
    }
    return number != 0 && length != 0;
}

static bool network_node(const uint8_t *node)
{
    if (node[0] != 3) {
        return false;
    }
    switch (node[1]) {
    case 0x0b:
    case 0x0c:
    case 0x0d:
    case 0x13:
    case 0x14:
    case 0x18:
    case 0x1c:
    case 0x1f:
    case 0x22:
        return true;
    default:
        return false;
    }
}

bool layer_gpt_path_matches(const uint8_t *path, size_t size, const uint8_t guid[16])
{
    if (size < 50 || layer_path_size(path, size) != size) {
        return false;
    }
    for (size_t pos = 0; pos < size - 4; pos += node_size(path + pos)) {
        const uint8_t *node = path + pos;
        if (node[0] == 4 && node[1] == 1) {
            return pos != 0 && size - pos == 46 && hard_drive(node) &&
                node[40] == 2 && node[41] == 2 && layer_equal(node + 24, guid, 16);
        }
        if (network_node(node)) {
            return false;
        }
        if (node[0] == 4 && node[1] != 2) {
            return false;
        }
    }
    return false;
}

bool layer_path_is_child(const uint8_t *parent, size_t parent_size, const uint8_t *child, size_t child_size)
{
    return parent_size > 4 && child_size > parent_size && layer_path_size(parent, parent_size) == parent_size &&
        layer_path_size(child, child_size) == child_size && layer_equal(parent, child, parent_size - 4);
}

bool layer_path_is_partition(const uint8_t *parent, size_t parent_size, const uint8_t *child, size_t child_size)
{
    if (!layer_path_is_child(parent, parent_size, child, child_size) || child_size - parent_size != 42) {
        return false;
    }
    const uint8_t *node = child + parent_size - 4;
    return hard_drive(node) && ((node[40] == 2 && node[41] == 2) ||
        (node[40] == 1 && (node[41] == 0 || node[41] == 1)));
}

size_t layer_file_path(uint8_t *out, size_t limit, const uint8_t *path, size_t path_size, const char *name)
{
    if (path_size < 4 || path_size > limit || layer_path_size(path, path_size) != path_size) {
        return 0;
    }
    size_t chars = 0;
    while (chars <= LAYER_NAME_MAX && name[chars] != '\0') {
        ++chars;
    }
    size_t size = 4 + 2 * (chars + 1);
    if (chars > LAYER_NAME_MAX || size > limit - path_size) {
        return 0;
    }
    size_t prefix = path_size - 4;
    for (size_t index = 0; index < prefix; ++index) {
        out[index] = path[index];
    }
    uint8_t *node = out + prefix;
    node[0] = 4;
    node[1] = 4;
    node[2] = (uint8_t)size;
    node[3] = (uint8_t)(size >> 8);
    for (size_t index = 0; index <= chars; ++index) {
        node[4 + index * 2] = (uint8_t)name[index];
        node[5 + index * 2] = 0;
    }
    node[size] = 0x7f;
    node[size + 1] = 0xff;
    node[size + 2] = 4;
    node[size + 3] = 0;
    return path_size + size;
}

static uint32_t read_little(const uint8_t *bytes, size_t count)
{
    uint32_t result = 0;
    while (count != 0) {
        result = (result << 8) | bytes[--count];
    }
    return result;
}

bool layer_is_efi_application(const uint8_t *image, size_t size)
{
    if (size < 64 || !layer_equal(image, "MZ", 2)) {
        return false;
    }
    size_t pe = read_little(image + 60, 4);
    if (pe < 64 || pe > size || size - pe < 24 + 72 || !layer_equal(image + pe, "PE\0\0", 4)) {
        return false;
    }
    const uint8_t *header = image + pe + 4;
    uint32_t optional = read_little(header + 16, 2);
    uint32_t flags = read_little(header + 18, 2);
    return read_little(header, 2) == 0x8664 && (flags & 0x2002) == 2 && optional >= 72 &&
        optional <= size - pe - 24 && read_little(header + 20, 2) == 0x20b &&
        read_little(header + 20 + 68, 2) == 10;
}

bool layer_block_offset(uint64_t disk_size, uint64_t lba, size_t length, uint64_t *offset)
{
    if (disk_size % LAYER_BLOCK_SIZE != 0 || length % LAYER_BLOCK_SIZE != 0 ||
        lba >= disk_size / LAYER_BLOCK_SIZE) {
        return false;
    }
    uint64_t start = lba * LAYER_BLOCK_SIZE;
    if (length > disk_size - start) {
        return false;
    }
    *offset = start;
    return true;
}
