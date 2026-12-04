#ifndef CLOUDOS_TEST_PROBE_EFI_H
#define CLOUDOS_TEST_PROBE_EFI_H

#include <stddef.h>
#include <stdint.h>

typedef void *efi_handle;
typedef uint64_t efi_status;
typedef uint8_t efi_bool;

#define EFI_API __attribute__((ms_abi))
#define EFI_ERROR(value) (UINT64_C(0x8000000000000000) | (value))

typedef struct {
    uint8_t bytes[16];
} efi_guid;

typedef struct {
    uint8_t before_boot_services[96];
    struct boot_services *boot;
} system_table;

typedef struct boot_services {
    uint8_t before_handle_protocol[152];
    efi_status (EFI_API *handle_protocol)(efi_handle, const efi_guid *, void **);
    uint8_t before_locate_device_path[24];
    efi_status (EFI_API *locate_device_path)(const efi_guid *, const uint8_t **, efi_handle *);
    void *install_configuration_table;
    efi_status (EFI_API *load_image)(efi_bool, efi_handle, const void *, const void *, size_t, efi_handle *);
    efi_status (EFI_API *start_image)(efi_handle, size_t *, uint16_t **);
} boot_services;

typedef struct {
    uint8_t before_device_handle[24];
    efi_handle device;
} loaded_image;

typedef struct {
    uint32_t id;
    efi_bool removable, present, partition, read_only, write_caching;
    uint32_t block_size, align;
    uint64_t last_block;
} block_media;

typedef struct block_io {
    uint64_t revision;
    block_media *media;
    void *reset;
    efi_status (EFI_API *read)(struct block_io *, uint32_t, uint64_t, size_t, void *);
    efi_status (EFI_API *write)(struct block_io *, uint32_t, uint64_t, size_t, const void *);
} block_io;

static const efi_guid loaded_image_guid = {{0xa1, 0x31, 0x1b, 0x5b, 0x62, 0x95, 0xd2, 0x11, 0x8e, 0x3f, 0x00, 0xa0, 0xc9, 0x69, 0x72, 0x3b}};
static const efi_guid device_path_guid = {{0x91, 0x6e, 0x57, 0x09, 0x3f, 0x6d, 0xd2, 0x11, 0x8e, 0x39, 0x00, 0xa0, 0xc9, 0x69, 0x72, 0x3b}};

_Static_assert(offsetof(system_table, boot) == 96, "system table ABI");
_Static_assert(offsetof(boot_services, load_image) == 200, "boot services ABI");
_Static_assert(offsetof(loaded_image, device) == 24, "loaded image ABI");
_Static_assert(offsetof(block_media, last_block) == 24, "block media ABI");

static inline void port8(uint16_t port, uint8_t value)
{
    __asm__ volatile("outb %0,%1" : : "a"(value), "Nd"(port));
}

static inline uint8_t in8(uint16_t port)
{
    uint8_t value;
    __asm__ volatile("inb %1,%0" : "=a"(value) : "Nd"(port));
    return value;
}

static inline void serial(const char *text)
{
    port8(0x3f9, 0);
    port8(0x3fb, 0x80);
    port8(0x3f8, 1);
    port8(0x3f9, 0);
    port8(0x3fb, 3);
    port8(0x3fa, 7);
    port8(0x3fc, 3);
    while (*text) {
        while ((in8(0x3fd) & 0x20) == 0) {
        }
        port8(0x3f8, (uint8_t)*text++);
    }
    while ((in8(0x3fd) & 0x40) == 0) {
    }
}

static inline _Noreturn void qemu_exit(uint32_t result)
{
    __asm__ volatile("outl %0,%1" : : "a"(result), "Nd"((uint16_t)0x501));
    for (;;) {
        __asm__ volatile("hlt");
    }
}

static inline void serial_status(const char *prefix, efi_status status)
{
    char number[19] = "0x";
    for (size_t digit = 0; digit < 16; digit++) {
        number[digit + 2] = "0123456789abcdef"[(status >> (60 - 4 * digit)) & 15];
    }
    serial(prefix);
    serial(number);
    serial("\r\n");
}

static inline int equal_bytes(const void *first, const void *second, size_t size)
{
    const uint8_t *left = first;
    const uint8_t *right = second;
    while (size-- != 0) {
        if (*left++ != *right++) {
            return 0;
        }
    }
    return 1;
}

#endif
