#include <stddef.h>
#include <stdint.h>

void *memcpy(void *restrict destination, const void *restrict source, size_t size)
{
    uint8_t *out = destination;
    const uint8_t *in = source;
    for (size_t index = 0; index < size; ++index) {
        out[index] = in[index];
    }
    return destination;
}

void *memset(void *destination, int value, size_t size)
{
    uint8_t *out = destination;
    for (size_t index = 0; index < size; ++index) {
        out[index] = (uint8_t)value;
    }
    return destination;
}
