const std = @import("std");
const efi = std.os.uefi;
const io = @import("probe.zig");
const ntfs = @cImport(@cInclude("ntfs_source.h"));
const wide = std.unicode.utf8ToUtf16LeStringLiteral;
const Sha256 = std.crypto.hash.sha2.Sha256;
const equal = std.mem.eql;
const read = std.mem.readInt;
const Permit = [416]u8;
const Ticket = [33]u8;
const vendor = efi.Guid{ .time_low = 0x62da17aa, .time_mid = 0x7b10, .time_high_and_version = 0x4a1e, .clock_seq_high_and_reserved = 0xae, .clock_seq_low = 0x22, .node = .{ 0x84, 0x36, 0x9c, 0x10, 0xac, 0x57 } };
const factory = @hasDecl(@import("root"), "factory_handoff");
const variable = if (factory) wide("CloudOSFactoryOnce") else wide("CloudOSDirectLab");
const lab = @hasDecl(@import("root"), "serial_lab");

pub fn valid(raw: *const Permit, ticket: *const Ticket, esp: [16]u8, entry: u16, secure: u8) bool {
    return entry == 0x7e17 and equal(u8, raw[0..8], "CLOUDEF1") and validBinding(raw, ticket, esp, secure);
}

pub fn validFactory(raw: *const Permit, ticket: *const Ticket, esp: [16]u8, entry: u16, secure: u8) bool {
    return entry == 0x7e18 and equal(u8, raw[0..8], "CLOUDFF1") and read(u64, raw[368..376], .little) != 0 and validBinding(raw, ticket, esp, secure);
}

fn validBinding(raw: *const Permit, ticket: *const Ticket, esp: [16]u8, secure: u8) bool {
    if (secure != 0 or ticket[0] != 1) return false;
    if (!equal(u8, raw[56..72], &esp) or equal(u8, raw[72..88], &esp) or equal(u8, raw[24..40], raw[40..56])) return false;
    for ([_]usize{ 8, 24, 40, 56, 72, 112 }) |offset| {
        if (std.mem.allEqual(u8, raw[offset..][0..16], 0)) return false;
    }
    if (raw[88] != 1 or raw[89] != 0 or raw[90] & 0x7f != 0 or !std.mem.allEqual(u8, raw[91..96], 0)) return false;
    if (read(u64, raw[96..104], .little) == 0 or read(u64, raw[104..112], .little) == 0) return false;
    const name = std.mem.sliceTo(raw[384..416], 0);
    if (name.len == 0 or name.len > 31) return false;
    for (name) |char| if (!std.ascii.isPrint(char)) return false;
    var digest: [32]u8 = undefined;
    Sha256.hash(raw, &digest, .{});
    return equal(u8, &digest, ticket[1..]);
}

fn input(port: u16) u8 {
    return asm volatile ("inb %[port], %[data]"
        : [data] "={al}" (-> u8),
        : [port] "{dx}" (port),
    );
}

fn output(port: u16, data: u8) void {
    asm volatile ("outb %[data], %[port]"
        :
        : [port] "{dx}" (port),
          [data] "{al}" (data),
    );
}

fn initPort(base: u16) void {
    output(base + 1, 0);
    output(base + 3, 0x80);
    output(base, 1);
    output(base + 1, 0);
    output(base + 3, 3);
    output(base + 2, 7);
    output(base + 4, 3);
}

fn show(text: []const u8) void {
    var buffer: [180:0]u16 = undefined;
    const count = std.unicode.utf8ToUtf16Le(&buffer, text) catch return;
    buffer[count] = 0;
    if (efi.system_table.con_out) |console| _ = console.outputString(buffer[0..count :0]) catch false;
    if (lab) for (text) |char| {
        for (0..2000) |_| if (input(0x3fd) & 0x20 != 0) break;
        output(0x3f8, char);
    };
}

fn select() !void {
    const keyboard = efi.system_table.con_in orelse return error.NoKeyboard;
    if (lab) initPort(0x2f8);
    show("Enter: start Windows    Esc: cancel\r\nDIRECT_READY\r\n");
    for (0..9000) |_| {
        if (keyboard.readKeyStroke()) |key| {
            if (key.scan_code == 0x17 or key.unicode_char == 27) return error.Cancelled;
            if (key.unicode_char == 13) return;
        } else |failure| if (failure != error.NotReady) return failure;
        if (lab and input(0x2fd) & 1 != 0) switch (input(0x2f8)) {
            13 => return,
            27 => return error.Cancelled,
            else => {},
        };
        try efi.system_table.boot_services.?.stall(10000);
    }
    return error.Timeout;
}

fn getTicket() !Ticket {
    var ticket: Ticket = undefined;
    const state = try efi.system_table.runtime_services.getVariable(variable, &vendor, &ticket) orelse return error.MissingTicket;
    if (state[0].len != ticket.len or @as(u32, @bitCast(state[1])) != 7) return error.InvalidTicket;
    return ticket;
}

fn consume(expected: Ticket, next: u8) !void {
    var current = try getTicket();
    if (current[0] != 1 or !equal(u8, &expected, &current)) return error.AlreadyUsed;
    current[0] = next;
    try efi.system_table.runtime_services.setVariable(variable, &vendor, .{ .non_volatile = true, .bootservice_access = true, .runtime_access = true }, &current);
    if (!equal(u8, &current, &try getTicket())) return error.WriteFailed;
}

fn checkFirmware(raw: *const Permit, ticket: *const Ticket, esp: [16]u8) !void {
    const runtime = efi.system_table.runtime_services;
    const global = &efi.tables.global_variable;
    var secure: [1]u8 = undefined;
    const state = try runtime.getVariable(wide("SecureBoot"), global, &secure) orelse return error.MissingSecureBoot;
    if (state[0].len != 1 or @as(u32, @bitCast(state[1])) != 6 or secure[0] != 0) return error.SecureBootRequiredOff;
    var current: [2]u8 = undefined;
    const entry = try runtime.getVariable(wide("BootCurrent"), global, &current) orelse return error.NoBootCurrent;
    const validate = if (factory) validFactory else valid;
    if (entry[0].len != 2 or !validate(raw, ticket, esp, read(u16, &current, .little), secure[0])) return error.InvalidPermit;
    if (try runtime.getVariableSize(wide("BootNext"), global) != null) return error.BootNextPending;
    var order: [512]u8 = undefined;
    const entries = try runtime.getVariable(wide("BootOrder"), global, &order) orelse return error.NoOrder;
    var digest: [32]u8 = undefined;
    Sha256.hash(entries[0], &digest, .{});
    if (!equal(u8, &digest, raw[192..224])) return error.OrderChanged;
}

var bounce: [65536]u8 align(4096) = undefined;
var volume: ntfs.ntfs_volume = undefined;
var stream: ntfs.ntfs_stream = undefined;
const Block = efi.protocol.BlockIo;

fn readAt(context: ?*anyopaque, offset: u64, dest: ?*anyopaque, length: usize) callconv(.c) c_int {
    const block: *Block = @ptrCast(@alignCast(context.?));
    const bytes: [*]u8 = @ptrCast(dest.?);
    var done: usize = 0;
    while (done < length) {
        const skip = (offset + done) % 512;
        const count = @min(length - done, bounce.len - skip);
        block.readBlocks(block.media.media_id, (offset + done) / 512, bounce[0..std.mem.alignForward(usize, skip + count, 512)]) catch return -1;
        @memcpy(bytes[done..][0..count], bounce[skip..][0..count]);
        done += count;
    }
    return 0;
}

pub fn isParent(bytes: [*]const u8, parent: []const u8) bool {
    var pos: usize = 0;
    while (pos < parent.len) {
        if (parent.len - pos < 4 or bytes[pos] == 0x7f) return false;
        const length = read(u16, bytes[pos + 2 ..][0..2], .little);
        if (length < 4 or length > parent.len - pos or !equal(u8, bytes[pos..][0..length], parent[pos..][0..length])) return false;
        pos += length;
    }
    return equal(u8, bytes[pos..][0..4], &.{ 0x7f, 0xff, 4, 0 });
}

fn findCache(prefix: []const u8, raw: *const Permit) !*Block {
    const boot = efi.system_table.boot_services.?;
    const handles = try boot.locateHandleBuffer(.{ .by_protocol = &Block.guid }) orelse return error.NoDrives;
    defer boot.freePool(@ptrCast(handles.ptr)) catch {};
    const parent = prefix[0 .. prefix.len - 42];
    var cache: ?*Block = null;
    var verified = false;
    for (handles) |handle| {
        const path = try boot.handleProtocol(efi.protocol.DevicePath, handle) orelse continue;
        const bytes: [*]const u8 = @ptrCast(path);
        const block = try boot.handleProtocol(Block, handle) orelse continue;
        if (block.media.block_size != 512 or block.media.io_align > 4096) continue;
        if (!block.media.logical_partition) {
            if (!isParent(bytes, parent)) continue;
            try block.readBlocks(block.media.media_id, 1, bounce[0..512]);
            if (verified or !equal(u8, bounce[0..8], "EFI PART") or !equal(u8, bounce[56..72], raw[112..128])) return error.WrongGPT;
            verified = true;
            continue;
        }
        const part = io.partition(path) catch continue;
        if (part.prefix.len != prefix.len or !equal(u8, part.prefix[0..parent.len], parent) or !equal(u8, &part.guid, raw[72..88])) continue;
        if (cache != null or read(u32, bytes[parent.len + 4 ..][0..4], .little) != 4) return error.AmbiguousCache;
        cache = block;
    }
    if (!verified) return error.MissingDisk;
    return cache orelse error.NoCache;
}

fn checkCache(prefix: []const u8, raw: *const Permit) !void {
    const block = try findCache(prefix, raw);
    if (lab) show("DIRECT_GPT_OK\r\n");
    try block.readBlocks(block.media.media_id, 0, bounce[0..512]);
    if (!equal(u8, bounce[72..80], raw[104..112])) return error.WrongVolume;
    if (ntfs.ntfs_mount_verified_cache(&volume, readAt, block, (block.media.last_block + 1) * 512, 512, raw[90]) != ntfs.NTFS_OK) return error.UnsafeNTFS;
    var path: [96]u8 = undefined;
    const name = if (factory) "\\CloudOS\\Systems\\Windows-factory" else try std.fmt.bufPrintZ(&path, "\\CloudOS\\Systems\\Windows-{s}", .{std.fmt.bytesToHex(raw[40..56], .lower)});
    var directory: u64 = undefined;
    if (ntfs.ntfs_find_directory(&volume, name.ptr, &directory) != ntfs.NTFS_OK) return error.NoInstance;
    if (lab) show("DIRECT_NTFS_OK\r\n");
    const sample = try efi.pool_allocator.alloc(u8, 4 << 20);
    defer efi.pool_allocator.free(sample);
    var version_buffer: [48]u8 = undefined;
    const version = if (factory) try std.fmt.bufPrintZ(&version_buffer, "version-{d}.vhdx", .{read(u64, raw[368..376], .little)}) else "version-1.vhdx";
    for ([_][*:0]const u8{ "active.vhdx", version.ptr, "base.vhdx" }, 0..) |file, index| {
        const expected = raw[224 + index * 48 ..][0..48];
        if (ntfs.ntfs_open_file(&volume, directory, file, &stream) != ntfs.NTFS_OK) return error.NoVHDX;
        if (stream.size != read(u64, expected[0..8], .little) or (index == 0 and stream.size != sample.len)) return error.SizeChanged;
        if (read(u32, volume.record[44..48], .little) != read(u64, expected[8..16], .little)) return error.MFTChanged;
        if (factory and !equal(u8, volume.record[16..18], raw[376 + 2 * index ..][0..2])) return error.MFTSequenceChanged;
        if (ntfs.ntfs_read_file(&volume, &stream, 0, sample.ptr, sample.len) != 0) return error.ReadVHDX;
        var digest: [32]u8 = undefined;
        Sha256.hash(sample, &digest, .{});
        if (!equal(u8, &digest, expected[16..48])) return error.VHDXChanged;
    }
}

fn run() !void {
    const boot = efi.system_table.boot_services.?;
    const loaded = try boot.handleProtocol(efi.protocol.LoadedImage, efi.handle) orelse return error.NoImage;
    const device = loaded.device_handle orelse return error.NoDevice;
    const path = try boot.handleProtocol(efi.protocol.DevicePath, device) orelse return error.NoPath;
    const esp = try io.partition(path);
    const fs = try boot.handleProtocol(efi.protocol.SimpleFileSystem, device) orelse return error.NoFS;
    const root = try fs.openVolume();
    defer root.close() catch {};
    var raw: Permit = undefined;
    const permit = if (factory) wide("\\EFI\\CloudOS\\FactoryDirect\\permit.bin") else wide("\\EFI\\CloudOS\\DirectLab\\permit.bin");
    if (try io.readFile(root, permit, &raw) != raw.len) return error.InvalidPermit;
    const ticket = try getTicket();
    try checkFirmware(&raw, &ticket, esp.guid);
    errdefer consume(ticket, 3) catch {};
    if (!factory) show("CloudOS Direct Lab | SecureBoot=0 | BootCurrent=7E17\r\n");
    const prefix = if (factory) "\\EFI\\Microsoft\\Boot\\" else try std.fmt.allocPrint(efi.pool_allocator, "\\EFI\\CloudOS\\Instances\\{s}\\{s}\\", .{ std.fmt.bytesToHex(raw[24..40], .lower), std.fmt.bytesToHex(raw[40..56], .lower) });
    defer if (!factory) efi.pool_allocator.free(prefix);
    const bcd = try io.instanceFile(prefix, "BCD");
    defer efi.pool_allocator.free(bcd);
    const manager = try io.instanceFile(prefix, "bootmgfw.efi");
    defer efi.pool_allocator.free(manager);
    var buffer: [4620]u8 = undefined;
    const target = try io.filePath(esp.prefix, manager, &buffer);
    for (0..(if (factory) 1 else 2)) |pass| {
        try checkCache(esp.prefix, &raw);
        if (lab) show("DIRECT_VHDX_OK\r\n");
        try io.verify(root, bcd, raw[128..160], if (factory) 16 << 20 else 1 << 20);
        try io.verify(root, manager, raw[160..192], 16 << 20);
        if (!factory and pass == 0) {
            var line: [128]u8 = undefined;
            show(try std.fmt.bufPrint(&line, "\r\n  {s}   |   V1 r{d}   |   Restore\r\n\r\n", .{ std.mem.sliceTo(raw[384..416], 0), read(u64, raw[96..104], .little) }));
            try select();
            show("DIRECT_ENTER\r\n");
        }
    }
    try checkFirmware(&raw, &ticket, esp.guid);
    try consume(ticket, 2);
    if (!factory) show("DIRECT_CONSUMED\r\n");
    const image = try boot.loadImage(false, efi.handle, .{ .device_path = target });
    _ = try boot.startImage(image);
    return error.ManagerReturned;
}

pub fn main() void {
    if (lab) initPort(0x3f8);
    if (!factory) show("\r\nDIRECT_START\r\n");
    run() catch |failure| {
        show("DIRECT_STOP ");
        show(@errorName(failure));
        show("\r\n");
        if (factory) {
            efi.system_table.boot_services.?.stall(2500000) catch {};
            efi.system_table.runtime_services.resetSystem(.cold, .success, null);
        }
        efi.system_table.runtime_services.resetSystem(.shutdown, .success, null);
    };
}
