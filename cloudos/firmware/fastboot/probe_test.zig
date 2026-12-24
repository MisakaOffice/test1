const std = @import("std");
const probe = @import("probe.zig");

test "device path ends immediately after UTF16 filename" {
    var output: [16]u8 = undefined;
    const name = std.unicode.utf8ToUtf16LeStringLiteral("X");
    _ = try probe.filePath(&.{ 1, 2, 4, 0 }, name, &output);
    try std.testing.expectEqualSlices(u8, &.{ 1, 2, 4, 0, 4, 4, 8, 0, 88, 0, 0, 0, 127, 255, 4, 0 }, &output);
    try std.testing.expectError(error.InvalidPath, probe.filePath(&.{ 1, 2, 4, 0 }, name, output[0..15]));
}

test "only one exact prepared ticket can authorize this ESP" {
    var raw = [_]u8{0x11} ** 136;
    @memcpy(raw[0..8], "CLOUDQA1");
    @memset(raw[24..40], 0xaa);
    @memset(raw[56..72], 0xbb);
    const esp = raw[56..72].*;
    var ticket: [33]u8 = undefined;
    ticket[0] = 1;
    std.crypto.hash.sha2.Sha256.hash(&raw, ticket[1..], .{});
    try std.testing.expect(probe.valid(&raw, &ticket, esp));
    try std.testing.expect(!probe.valid(&raw, &ticket, [_]u8{0} ** 16));
    for (0..raw.len) |offset| {
        raw[offset] ^= 1;
        try std.testing.expect(!probe.valid(&raw, &ticket, esp));
        raw[offset] ^= 1;
    }
    for ([_]u8{ 0, 2, 3, 255 }) |state| {
        ticket[0] = state;
        try std.testing.expect(!probe.valid(&raw, &ticket, esp));
    }
}
