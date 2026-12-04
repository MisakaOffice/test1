#ifndef CLOUDOS_LAYER_HANDOFF_RECORD_H
#define CLOUDOS_LAYER_HANDOFF_RECORD_H

#include <stddef.h>

#define CLOUD_HANDOFF_SIZE 580u

static inline int cloud_handoff_guid_pair(const unsigned char *esp, const unsigned char *volume)
{
    unsigned esp_bits = 0, volume_bits = 0, difference = 0;
    if (!esp || !volume) return 0;
    for (size_t index = 0; index < 16; ++index) {
        esp_bits |= esp[index];
        volume_bits |= volume[index];
        difference |= esp[index] ^ volume[index];
    }
    return esp_bits && volume_bits && difference;
}

static inline int cloud_handoff_string(unsigned char *out, const char *value)
{
    if (!value || !value[0]) return 0;
    for (size_t index = 0; index < 256; ++index) {
        unsigned char byte = (unsigned char)value[index];
        if (!byte) {
            for (; index < 256; ++index) out[index] = 0;
            return 1;
        }
        if (byte < 32 || byte > 126) return 0;
        out[index] = byte;
    }
    return 0;
}

static inline int cloud_handoff_build(unsigned char *out, const void *esp_guid, const void *volume_guid,
                                      const char *directory, const char *image)
{
    static const unsigned char header[36] = {'C','L','H','B',0x44,2,0,0,1,0,'C','L','O','U','D','O',
        'C','L','D','H','N','D','0','1',1,0,0,0,'C','L','O','S',1,0,0,0};
    const unsigned char *esp = (const unsigned char *)esp_guid, *volume = (const unsigned char *)volume_guid;
    unsigned char sum = 0;
    if (!out || !cloud_handoff_guid_pair(esp, volume)) return 0;
    for (size_t index = 0; index < sizeof(header); ++index) out[index] = header[index];
    for (size_t index = 0; index < 16; ++index) {
        out[36 + index] = esp[index];
        out[52 + index] = volume[index];
    }
    if (!cloud_handoff_string(out + 68, directory) || !cloud_handoff_string(out + 324, image)) return 0;
    for (size_t index = 0; index < CLOUD_HANDOFF_SIZE; ++index) sum += out[index];
    out[9] = (unsigned char)(0 - sum);
    return 1;
}

static inline int cloud_handoff_matches(const void *table, size_t length, const void *esp_guid,
                                        const void *volume_guid, const char *directory, const char *image)
{
    unsigned char expected[CLOUD_HANDOFF_SIZE];
    if (!table || length != sizeof(expected) || !cloud_handoff_build(expected, esp_guid, volume_guid, directory, image)) return 0;
    for (size_t index = 0; index < sizeof(expected); ++index) {
        if (((const unsigned char *)table)[index] != expected[index]) return 0;
    }
    return 1;
}

#endif
