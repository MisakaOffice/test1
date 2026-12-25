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

test "volume prefix matches a filesystem handle and its loaded file path" {
    const volume = [_]u8{
        1, 0, 6,  0, 0, 0,
        4, 1, 42, 0,
    } ++ ([_]u8{0xaa} ** 38) ++ [_]u8{ 0x7f, 0xff, 4, 0 };
    var file: [60]u8 = undefined;
    @memcpy(file[0 .. volume.len - 4], volume[0 .. volume.len - 4]);
    @memcpy(file[volume.len - 4 ..], &[_]u8{
        4,    4,    8, 0, 88, 0, 0, 0,
        0x7f, 0xff, 4, 0,
    });
    const volume_prefix = try probe.espPrefix(@ptrCast(&volume));
    const file_prefix = try probe.espPrefix(@ptrCast(&file));
    try std.testing.expectEqualSlices(u8, volume[0 .. volume.len - 4], volume_prefix);
    try std.testing.expectEqualSlices(u8, volume_prefix, file_prefix);
}

test "device path prefix rejects missing or truncated volume nodes" {
    const end_only = [_]u8{ 0x7f, 0xff, 4, 0 };
    try std.testing.expectError(error.WrongESP, probe.espPrefix(@ptrCast(&end_only)));
    const truncated = [_]u8{ 1, 0, 8, 0, 0, 0, 0x7f, 0xff, 4, 0 };
    try std.testing.expectError(error.WrongESP, probe.espPrefix(@ptrCast(&truncated)));
}

test "ESP selection requires a unique candidate or loaded path match" {
    const first = [_]u8{ 1, 2, 3 };
    const second = [_]u8{ 4, 5, 6 };
    try std.testing.expectEqual(@as(?usize, 0), probe.selectEsp(&.{&first}, null));
    try std.testing.expectEqual(@as(?usize, null), probe.selectEsp(&.{}, null));
    try std.testing.expectEqual(@as(?usize, null), probe.selectEsp(&.{ &first, &second }, null));
    try std.testing.expectEqual(@as(?usize, 1), probe.selectEsp(&.{ &first, &second }, &second));
    try std.testing.expectEqual(@as(?usize, null), probe.selectEsp(&.{ &first, &second }, &.{ 7, 8, 9 }));
}
