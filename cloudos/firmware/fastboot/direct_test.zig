const std = @import("std");
const direct = @import("direct.zig");

test "factory permit cannot be used as a lab permit or with another generation" {
    var raw = [_]u8{1} ** 416;
    @memcpy(raw[0..8], "CLOUDFF1");
    @memset(raw[40..56], 2);
    @memset(raw[56..72], 3);
    @memset(raw[72..88], 4);
    @memset(raw[89..96], 0);
    @memset(raw[384..416], 0);
    @memcpy(raw[384..391], "Windows");
    std.mem.writeInt(u64, raw[368..376], 3, .little);
    var ticket = [_]u8{1} ** 33;
    std.crypto.hash.sha2.Sha256.hash(&raw, ticket[1..], .{});
    const esp = raw[56..72].*;
    try std.testing.expect(direct.validFactory(&raw, &ticket, esp, 0x7e18, 0));
    try std.testing.expect(!direct.validFactory(&raw, &ticket, esp, 0x7e17, 0));
    try std.testing.expect(!direct.valid(&raw, &ticket, esp, 0x7e17, 0));
    try std.testing.expect(!direct.validFactory(&raw, &ticket, esp, 0x7e18, 1));
    raw[368] = 2;
    try std.testing.expect(!direct.validFactory(&raw, &ticket, esp, 0x7e18, 0));
    raw[368] = 0;
    std.crypto.hash.sha2.Sha256.hash(&raw, ticket[1..], .{});
    try std.testing.expect(!direct.validFactory(&raw, &ticket, esp, 0x7e18, 0));
}

test "physical device path matches the entire parent and stops at the end node" {
    const parent = [_]u8{ 1, 1, 6, 0, 2, 3, 3, 18, 5, 0, 1 };
    const physical = parent ++ [_]u8{ 127, 255, 4, 0 };
    try std.testing.expect(direct.isParent(&physical, &parent));
    var damaged = physical;
    damaged[2] = 0;
    try std.testing.expect(!direct.isParent(&damaged, &parent));
    damaged = physical;
    damaged[parent.len] = 4;
    try std.testing.expect(!direct.isParent(&damaged, &parent));
    try std.testing.expect(!direct.isParent(&physical, parent[0..6]));
}

test "a prepared ticket cannot authorize another ESP, manifest, state or firmware entry" {
    var data = [_]u8{1} ** 416;
    @memcpy(data[0..8], "CLOUDEF1");
    @memset(data[40..56], 2);
    @memset(data[56..72], 3);
    @memset(data[72..88], 4);
    data[88] = 1;
    @memset(data[89..96], 0);
    @memset(data[384..416], 0);
    @memcpy(data[384..388], "Test");
    var ticket = [_]u8{1} ** 33;
    std.crypto.hash.sha2.Sha256.hash(&data, ticket[1..], .{});
    const esp = data[56..72].*;
    try std.testing.expect(direct.valid(&data, &ticket, esp, 0x7e17, 0));
    try std.testing.expect(!direct.valid(&data, &ticket, esp, 0x7e17, 1));
    try std.testing.expect(!direct.valid(&data, &ticket, esp, 1, 0));
    try std.testing.expect(!direct.valid(&data, &ticket, data[72..88].*, 0x7e17, 0));
    for (0..data.len) |index| {
        data[index] ^= 8;
        try std.testing.expect(!direct.valid(&data, &ticket, esp, 0x7e17, 0));
        data[index] ^= 8;
    }
    for ([_]u8{ 0, 2, 3, 4, 255 }) |state| {
        ticket[0] = state;
        try std.testing.expect(!direct.valid(&data, &ticket, esp, 0x7e17, 0));
    }
}
