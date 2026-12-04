#include <assert.h>
#include <string.h>
#include "record.h"

int main(void)
{
    unsigned char esp[16] = {1}, data[16] = {2}, table[CLOUD_HANDOFF_SIZE];
    assert(cloud_handoff_build(table, esp, data, "\\systems\\demo", "guest.qcow2"));
    assert(cloud_handoff_matches(table, sizeof(table), esp, data, "\\systems\\demo", "guest.qcow2"));
    assert(!cloud_handoff_matches(table, sizeof(table), data, esp, "\\systems\\demo", "guest.qcow2"));
    assert(!cloud_handoff_matches(table, sizeof(table), esp, data, "\\systems\\demo", "admin.qcow2"));
    assert(!cloud_handoff_matches(table, sizeof(table)-1, esp, data, "\\systems\\demo", "guest.qcow2"));
    table[200] = 1;
    assert(!cloud_handoff_matches(table, sizeof(table), esp, data, "\\systems\\demo", "guest.qcow2"));
    table[9]--;
    assert(!cloud_handoff_matches(table, sizeof(table), esp, data, "\\systems\\demo", "guest.qcow2"));
    char too_long[257];
    memset(too_long, 'x', 256);
    too_long[256] = 0;
    assert(!cloud_handoff_build(table, esp, data, "\\systems\\demo", too_long));
    assert(!cloud_handoff_build(table, esp, esp, "\\systems\\demo", "guest.qcow2"));
    return 0;
}
