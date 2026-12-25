const std = @import("std");
const efi = std.os.uefi;
const wide = std.unicode.utf8ToUtf16LeStringLiteral;
const Sha256 = std.crypto.hash.sha2.Sha256;
const equal = std.mem.eql;
const vendor = efi.Guid{
    .time_low = 0x6d8c0df4,
    .time_mid = 0xf886,
    .time_high_and_version = 0x4d46,
    .clock_seq_high_and_reserved = 0x86,
    .clock_seq_low = 0xb3,
    .node = .{ 0xac, 0x91, 0x71, 0x0a, 0x63, 0x92 },
};
const variable = wide("CloudOSProbe");
const Permit = [136]u8;
const Ticket = [33]u8;

pub fn valid(raw: *const Permit, ticket: *const Ticket, esp: [16]u8) bool {
    var digest: [32]u8 = undefined;
    Sha256.hash(raw, &digest, .{});
    if (ticket[0] != 1 or !equal(u8, &digest, ticket[1..]) or !equal(u8, raw[0..8], "CLOUDQA1")) return false;
    for ([_]usize{ 8, 24, 40, 56 }) |start| {
        if (std.mem.allEqual(u8, raw[start..][0..16], 0)) return false;
    }
    return equal(u8, raw[56..72], &esp) and !equal(u8, raw[24..40], raw[40..56]) and
        !equal(u8, raw[24..40], &esp) and !equal(u8, raw[40..56], &esp);
}

fn show(comptime text: []const u8) void {
    const console = efi.system_table.con_out orelse return;
    _ = console.outputString(wide(text ++ "\r\n")) catch return;
}

pub fn readFile(root: *efi.protocol.File, name: [:0]const u16, out: []u8) !usize {
    const file = try root.open(name.ptr, .read, .{});
    defer file.close() catch {};
    var count: usize = 0;
    while (count < out.len) {
        const amount = try file.read(out[count..]);
        if (amount == 0) return count;
        count += amount;
    }
    var tail: [1]u8 = undefined;
    if (try file.read(&tail) != 0) return error.FileTooLarge;
    return count;
}

pub fn verify(root: *efi.protocol.File, name: [:0]const u16, expected: *const [32]u8, maximum: usize) !void {
    const bytes = try efi.pool_allocator.alloc(u8, maximum);
    defer efi.pool_allocator.free(bytes);
    const count = try readFile(root, name, bytes);
    var actual: [32]u8 = undefined;
    Sha256.hash(bytes[0..count], &actual, .{});
    if (count == 0 or !equal(u8, &actual, expected)) return error.TargetChanged;
}

fn readTicket() !Ticket {
    var ticket: Ticket = undefined;
    const state = try efi.system_table.runtime_services.getVariable(variable, &vendor, &ticket) orelse return error.MissingTicket;
    if (state[0].len != ticket.len or @as(u32, @bitCast(state[1])) != 7) return error.InvalidTicket;
    return ticket;
}

fn consume(expected: Ticket, next: u8) !void {
    const current = try readTicket();
    if (current[0] != 1 or !equal(u8, &expected, &current)) return error.AlreadyUsed;
    var updated = current;
    updated[0] = next;
    try efi.system_table.runtime_services.setVariable(variable, &vendor, .{ .non_volatile = true, .bootservice_access = true, .runtime_access = true }, &updated);
    const observed = try readTicket();
    if (!equal(u8, &updated, &observed)) return error.WriteFailed;
}

const Partition = struct { guid: [16]u8, prefix: []const u8 };

pub fn espPrefix(path: *const efi.protocol.DevicePath) ![]const u8 {
    const bytes: [*]const u8 = @ptrCast(path);
    var pos: usize = 0;
    while (pos + 4 <= 4096) {
        const node = bytes + pos;
        const length = std.mem.readInt(u16, node[2..4], .little);
        if (length < 4 or pos + length > 4096) return error.WrongESP;
        if (node[0] == 0x7f or node[0] == 4 and node[1] == 4) {
            if (pos == 0) return error.WrongESP;
            return bytes[0..pos];
        }
        pos += length;
    }
    return error.WrongESP;
}

pub fn selectEsp(prefixes: []const []const u8, loaded: ?[]const u8) ?usize {
    if (prefixes.len == 1) return 0;
    const target = loaded orelse return null;
    var match: ?usize = null;
    for (prefixes, 0..) |prefix, index| {
        if (!equal(u8, prefix, target)) continue;
        if (match != null) return null;
        match = index;
    }
    return match;
}

pub fn partition(path: *const efi.protocol.DevicePath) !Partition {
    const bytes: [*]const u8 = @ptrCast(path);
    var pos: usize = 0;
    while (pos + 4 <= 4096) {
        const node = bytes + pos;
        const length = std.mem.readInt(u16, node[2..4], .little);
        if (length < 4 or pos + length > 4092 or node[0] == 0x7f) break;
        if (node[0] == 4) {
            if (node[1] != 1 or length != 42 or node[40] != 2 or node[41] != 2 or !equal(u8, node[42..46], &.{ 0x7f, 0xff, 4, 0 })) break;
            return .{ .guid = node[24..40].*, .prefix = bytes[0..][0 .. pos + 42] };
        }
        pos += length;
    }
    return error.WrongESP;
}

pub fn filePath(prefix: []const u8, name: [:0]const u16, output: []u8) !*const efi.protocol.DevicePath {
    if (name.len == 0 or name.len > 255 or prefix.len > 4096) return error.InvalidPath;
    const length = 4 + 2 * (name.len + 1);
    if (prefix.len + length + 4 > output.len) return error.InvalidPath;
    @memcpy(output[0..prefix.len], prefix);
    const node = output[prefix.len..];
    @memcpy(node[0..2], &[_]u8{ 4, 4 });
    std.mem.writeInt(u16, node[2..4], @intCast(length), .little);
    @memcpy(node[4..length], std.mem.sliceAsBytes(name[0 .. name.len + 1]));
    @memcpy(node[length..][0..4], &[_]u8{ 0x7f, 0xff, 4, 0 });
    return @ptrCast(output.ptr);
}

pub fn instanceFile(prefix: []const u8, name: []const u8) ![:0]u16 {
    const ascii = try std.mem.concat(efi.pool_allocator, u8, &.{ prefix, name });
    defer efi.pool_allocator.free(ascii);
    return std.unicode.utf8ToUtf16LeAllocZ(efi.pool_allocator, ascii);
}

fn run() !void {
    const boot = efi.system_table.boot_services.?;
    const runtime = efi.system_table.runtime_services;
    var current: [2]u8 = undefined;
    const entry = try runtime.getVariable(wide("BootCurrent"), &efi.tables.global_variable, &current) orelse return error.WrongEntry;
    if (entry[0].len != 2 or std.mem.readInt(u16, &current, .little) != 0x7e03) return error.WrongEntry;
    if (try runtime.getVariableSize(wide("BootNext"), &efi.tables.global_variable) != null) return error.BootNextPending;
    const loaded = try boot.handleProtocol(efi.protocol.LoadedImage, efi.handle) orelse return error.NoImage;
    const device = loaded.device_handle orelse return error.NoDevice;
    const path = try boot.handleProtocol(efi.protocol.DevicePath, device) orelse return error.NoPath;
    const fs = try boot.handleProtocol(efi.protocol.SimpleFileSystem, device) orelse return error.NoFS;
    const root = try fs.openVolume();
    defer root.close() catch {};
    var raw: Permit = undefined;
    if (try readFile(root, wide("\\EFI\\CloudOS\\probe.bin"), &raw) != raw.len) return error.InvalidPermit;
    const ticket = try readTicket();
    const esp = try partition(path);
    if (!valid(&raw, &ticket, esp.guid)) return error.InvalidPermit;
    errdefer consume(ticket, 3) catch {};
    const prefix = try std.fmt.allocPrint(efi.pool_allocator, "\\EFI\\CloudOS\\Instances\\{s}\\{s}\\", .{ std.fmt.bytesToHex(raw[24..40], .lower), std.fmt.bytesToHex(raw[40..56], .lower) });
    defer efi.pool_allocator.free(prefix);
    const bcd = try instanceFile(prefix, "BCD");
    defer efi.pool_allocator.free(bcd);
    const manager = try instanceFile(prefix, "bootmgfw.efi");
    defer efi.pool_allocator.free(manager);
    const input = efi.system_table.con_in orelse return error.NoKeyboard;
    show("CloudOS | Isolated BCD probe | Enter: start  Esc: cancel");
    while (true) {
        _ = try boot.waitForEvent(&.{input.wait_for_key});
        const key = try input.readKeyStroke();
        if (key.scan_code == 0x17 or key.unicode_char == 27) return error.Cancelled;
        if (key.unicode_char == 13) break;
    }
    show("CLOUDOS_PROBE_VERIFY");
    try verify(root, bcd, raw[72..104], 1 << 20);
    show("CLOUDOS_PROBE_BCD_OK");
    try verify(root, manager, raw[104..136], 16 << 20);
    show("CLOUDOS_PROBE_MANAGER_OK");
    var buffer: [4620]u8 = undefined;
    const target = try filePath(esp.prefix, manager, &buffer);
    show("CLOUDOS_PROBE_PATH_OK");
    try consume(ticket, 2);
    show("CLOUDOS_PROBE_CONSUMED");
    const image = try boot.loadImage(false, efi.handle, .{ .device_path = target });
    _ = try boot.startImage(image);
    return error.ManagerReturned;
}

pub fn main() void {
    run() catch |failure| {
        show("CLOUDOS_PROBE_STOP");
        const name = std.unicode.utf8ToUtf16LeAllocZ(efi.pool_allocator, @errorName(failure)) catch return;
        defer efi.pool_allocator.free(name);
        if (efi.system_table.con_out) |console| _ = console.outputString(name) catch false;
        efi.system_table.runtime_services.resetSystem(.shutdown, .success, null);
    };
}
