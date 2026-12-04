#ifndef CLOUDOS_TEST_PROBE_ACPI_H
#define CLOUDOS_TEST_PROBE_ACPI_H

#include "probe_efi.h"
#include "../../firmware/handoffnode/record.h"

typedef struct {
    efi_guid guid;
    const uint8_t *root;
} probe_table;

static uint64_t probe_integer(const uint8_t *bytes, size_t size)
{
    uint64_t value = 0;
    for (size_t index = size; index > 0; --index) value = (value << 8) | bytes[index - 1];
    return value;
}

static int probe_checksum(const uint8_t *bytes, size_t size)
{
    uint8_t sum = 0;
    for (size_t index = 0; index < size; ++index) sum += bytes[index];
    return sum == 0;
}

static int probe_layer_acpi(const system_table *system)
{
    static const efi_guid acpi2 = {{0x71,0xe8,0x68,0x88,0xf1,0xe4,0xd3,0x11,0xbc,0x22,0x00,0x80,0xc7,0x3c,0x88,0x81}};
    const uint8_t *base = (const uint8_t *)system;
    size_t count = (size_t)probe_integer(base + 104, 8);
    const probe_table *tables = (const probe_table *)(uintptr_t)probe_integer(base + 112, 8);
    if (count > 2048 || !tables) return 0;
    for (size_t index = 0; index < count; ++index) {
        if (!equal_bytes(&tables[index].guid, &acpi2, sizeof(acpi2))) continue;
        const uint8_t *rsdp = tables[index].root;
        if (!rsdp || !equal_bytes(rsdp,"RSD PTR ",8) || rsdp[15] < 2 || !probe_checksum(rsdp,36)) return 0;
        const uint8_t *xsdt = (const uint8_t *)(uintptr_t)probe_integer(rsdp + 24, 8);
        if (!xsdt || !equal_bytes(xsdt,"XSDT",4)) return 0;
        size_t length = (size_t)probe_integer(xsdt + 4,4);
        if (length < 36 || length > 65536 || (length - 36) % 8 || !probe_checksum(xsdt,length)) return 0;
        unsigned matches = 0, records = 0;
        for (size_t offset = 36; offset < length; offset += 8) {
            const uint8_t *table = (const uint8_t *)(uintptr_t)probe_integer(xsdt + offset,8);
            if (table && equal_bytes(table,"CLHB",4)) {
                static const uint8_t esp[] = {0x19,0x32,0x64,0x08,0x91,0x27,0x16,0x55,1,2,3,4,5,6,7,8};
                static const uint8_t volume[] = {4,3,2,1,6,5,8,7,9,10,11,12,13,14,15,16};
                size_t size = (size_t)probe_integer(table + 4,4);
                if (size != CLOUD_HANDOFF_SIZE || !probe_checksum(table,size)) return 0;
                const char *image = (const char *)(table + 324);
                if (!cloud_handoff_matches(table,size,esp,volume,"\\TCI\\DEMO",image)) return 0;
                ++records;
            }
            if (!table || !equal_bytes(table,"SSDT",4) || !equal_bytes(table + 10,"CLOUDOCLDLYR01",14)) continue;
            size_t size = (size_t)probe_integer(table + 4,4);
            if (size < 46 || size > 256 || !probe_checksum(table,size)) return 0;
            for (size_t pos = 36; pos + 10 <= size; ++pos) {
                if (table[pos] == 0x0d && equal_bytes(table + pos + 1,"CLOS0001",9)) ++matches;
            }
        }
        return matches == 1 && records == 1;
    }
    return 0;
}

#endif
