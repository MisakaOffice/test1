const std = @import("std");
const efi = std.os.uefi;
const bc = @import("bootconfig.zig");
const io = @import("probe.zig");

const LoadFile2 = extern struct {
    load_file: *const fn (*LoadFile2, *const efi.protocol.DevicePath, bool, *usize, ?[*]u8) callconv(efi.cc) efi.Status,

    pub const guid align(8) = efi.Guid{
        .time_low = 0x4006c0c1,
        .time_mid = 0xfcb3,
        .time_high_and_version = 0x403e,
        .clock_seq_high_and_reserved = 0x99,
        .clock_seq_low = 0x6d,
        .node = .{ 0x4a, 0x6c, 0x87, 0x24, 0xe0, 0x6d },
    };
};

const initrd_guid_bytes = [_]u8{
    0x27, 0xe4, 0x68, 0x55, 0xfc, 0x68, 0x3d, 0x4f,
    0xac, 0x74, 0xca, 0x55, 0x52, 0x31, 0xcc, 0x68,
};

var initrd_file: ?*efi.protocol.File = null;
var initrd_size: usize = 0;
var load_file2_instance: LoadFile2 = .{ .load_file = loadFile2Read };

fn loadFile2Read(_: *LoadFile2, _: *const efi.protocol.DevicePath, _: bool, buffer_size: *usize, buffer: ?[*]u8) callconv(efi.cc) efi.Status {
    const file = initrd_file orelse return .not_found;
    const out = buffer orelse {
        buffer_size.* = initrd_size;
        return .buffer_too_small;
    };
    if (buffer_size.* < initrd_size) {
        buffer_size.* = initrd_size;
        return .buffer_too_small;
    }
    file.setPosition(0) catch return .device_error;
    var done: usize = 0;
    while (done < initrd_size) {
        const amount = file.read(out[done..initrd_size]) catch return .device_error;
        if (amount == 0) return .device_error;
        done += amount;
    }
    buffer_size.* = initrd_size;
    return .success;
}

pub fn boot(root: *efi.protocol.File, prefix: []const u8, config: *const bc.Config) !void {
    if (config.cmdline.len == 0) return error.NoCmdline;
    const boot_services = efi.system_table.boot_services.?;

    var kernel_buffer: [128]u8 = undefined;
    const kernel_path = try bc.linuxStagedFile(config, "kernel", &kernel_buffer);
    var initrd_buffer: [128]u8 = undefined;
    const initrd_path = try bc.linuxStagedFile(config, "initrd", &initrd_buffer);

    const initrd_name = try std.unicode.utf8ToUtf16LeAllocZ(efi.pool_allocator, initrd_path);
    defer efi.pool_allocator.free(initrd_name);
    const initrd = root.open(initrd_name.ptr, .read, .{}) catch return error.NoInitrd;
    errdefer initrd.close() catch {};
    var info_buffer: [512]u8 align(8) = undefined;
    const info = initrd.getInfo(.file, info_buffer[0..]) catch return error.NoInitrd;
    if (info.file_size == 0 or info.file_size > 512 << 20) return error.InvalidInitrd;
    initrd_file = initrd;
    initrd_size = @intCast(info.file_size);

    var device_path: [24]u8 align(8) = undefined;
    device_path[0] = 0x04;
    device_path[1] = 0x03;
    std.mem.writeInt(u16, device_path[2..4], 20, .little);
    @memcpy(device_path[4..20], &initrd_guid_bytes);
    device_path[20] = 0x7f;
    device_path[21] = 0xff;
    std.mem.writeInt(u16, device_path[22..24], 4, .little);
    var handle: ?efi.Handle = null;
    const handle_ptr: efi.Handle = @ptrCast(&handle);
    const install_status = boot_services._installProtocolInterface(
        handle_ptr,
        &LoadFile2.guid,
        .native,
        @as(*anyopaque, @ptrCast(&load_file2_instance)),
    );
    if (install_status != .success) return error.InstallLoadFile2Failed;
    const path_status = boot_services._installProtocolInterface(
        handle_ptr,
        &efi.protocol.DevicePath.guid,
        .native,
        @as(*anyopaque, @ptrCast(&device_path)),
    );
    if (path_status != .success) return error.InstallDevicePathFailed;

    const kernel_name = try std.unicode.utf8ToUtf16LeAllocZ(efi.pool_allocator, kernel_path);
    defer efi.pool_allocator.free(kernel_name);
    var path_buffer: [4620]u8 = undefined;
    const target = try io.filePath(prefix, kernel_name, &path_buffer);
    const image = try boot_services.loadImage(false, efi.handle, .{ .device_path = target });
    const loaded = try boot_services.handleProtocol(efi.protocol.LoadedImage, image) orelse return error.NoLoadedImage;
    const options = try std.unicode.utf8ToUtf16LeAllocZ(efi.pool_allocator, config.cmdline);
    loaded.load_options = @ptrCast(options.ptr);
    loaded.load_options_size = @intCast((options.len + 1) * 2);
    _ = boot_services.startImage(image) catch |err| {
        _ = boot_services.unloadImage(image) catch {};
        return err;
    };
    return error.KernelReturned;
}

test "LoadFile2 protocol GUID matches the UEFI specification" {
    const guid = LoadFile2.guid;
    try std.testing.expectEqual(@as(u32, 0x4006c0c1), guid.time_low);
    try std.testing.expectEqual(@as(u16, 0xfcb3), guid.time_mid);
    try std.testing.expectEqual(@as(u16, 0x403e), guid.time_high_and_version);
    try std.testing.expectEqual(@as(u8, 0x99), guid.clock_seq_high_and_reserved);
    try std.testing.expectEqual(@as(u8, 0x6d), guid.clock_seq_low);
    try std.testing.expectEqualSlices(u8, &.{ 0x4a, 0x6c, 0x87, 0x24, 0xe0, 0x6d }, &guid.node);
}
