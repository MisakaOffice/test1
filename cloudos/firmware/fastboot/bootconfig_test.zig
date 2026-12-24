const std = @import("std");
const bc = @import("bootconfig.zig");

const instance_hex = "0123456789abcdef0123456789abcdef";
const pool_hex = "fedcba9876543210fedcba9876543210";
const instance_bytes: [32]u8 = instance_hex.*;
const pool_bytes: [32]u8 = pool_hex.*;

fn sample(comptime kind: []const u8) bc.Config {
    return bc.Config{
        .kind = if (std.mem.eql(u8, kind, "windows")) .windows else .linux,
        .instance = instance_bytes,
        .pool = if (std.mem.eql(u8, kind, "windows")) pool_bytes else [_]u8{'0'} ** 32,
        .mode = .persist,
        .slot = .v1,
        .timeout_ms = 3000,
    };
}

test "render and parse default boot configuration" {
    var output: [512]u8 = undefined;
    const windows = try bc.render(sample("windows"), "Windows 10", &output);
    const parsed = try bc.parse(windows);
    try std.testing.expect(parsed.kind == .windows);
    try std.testing.expect(parsed.mode == .persist);
    try std.testing.expect(parsed.slot == .v1);
    try std.testing.expectEqualStrings("Windows 10", parsed.label);
    var path_buffer: [192]u8 = undefined;
    const path = try bc.windowsLoaderPath(&parsed, &path_buffer);
    try std.testing.expectEqualStrings("\\EFI\\CloudOS\\Instances\\" ++ pool_hex ++ "\\" ++ instance_hex ++ "\\bootmgfw.efi", path);

    var linux_config = sample("linux");
    linux_config.mode = .restore;
    linux_config.slot = .v0;
    const linux = try bc.render(linux_config, "Debian", &output);
    const parsed_linux = try bc.parse(linux);
    try std.testing.expect(parsed_linux.kind == .linux);
    var menu_buffer: [96]u8 = undefined;
    try std.testing.expectEqualStrings("cloudos-linux-" ++ instance_hex ++ "-v0-restore", try bc.linuxMenuId(&parsed_linux, &menu_buffer));
    var staged_buffer: [128]u8 = undefined;
    try std.testing.expectEqualStrings(
        "\\EFI\\CloudOS\\Instances\\" ++ instance_hex ++ "\\linux\\v0-restore\\kernel",
        try bc.linuxStagedFile(&parsed_linux, "kernel", &staged_buffer),
    );
}

test "reject tampered or invalid configuration" {
    var output: [512]u8 = undefined;
    const text = try bc.render(sample("windows"), "Windows", &output);
    var corrupt: [512]u8 = undefined;
    @memcpy(corrupt[0..text.len], text);
    corrupt[text.len - 2] = if (corrupt[text.len - 2] == '0') '1' else '0';
    try std.testing.expectError(error.BadChecksum, bc.parse(corrupt[0..text.len]));

    var restore_windows = sample("windows");
    restore_windows.mode = .restore;
    const restore_text = try bc.render(restore_windows, "Windows", &output);
    try std.testing.expectError(error.InvalidValue, bc.parse(restore_text));

    const unknown = "version=1\nkind=linux\ninstance=" ++ instance_hex ++ "\nslot=v0\nmode=restore\nunknown=1\ncheck=" ++ "0" ** 64 ++ "\n";
    try std.testing.expectError(error.UnknownKey, bc.parse(unknown));
}

test "grub environment block round trip" {
    var buffer: [1024]u8 = undefined;
    try std.testing.expect(bc.writeEnv(&buffer, "skip", "1"));
    try std.testing.expect(bc.envMatches(&buffer, "skip", "1"));
    try std.testing.expectEqual(@as(u8, '#'), buffer[1023]);
    try std.testing.expect(!bc.writeEnv(&buffer, "skip", "line\nbreak"));
}
