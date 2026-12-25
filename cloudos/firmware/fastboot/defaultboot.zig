const std = @import("std");
const efi = std.os.uefi;
const bc = @import("bootconfig.zig");
const io = @import("probe.zig");
const gfx = @import("gfx.zig");
const linuxstub = @import("linuxstub.zig");
const wide = std.unicode.utf8ToUtf16LeStringLiteral;

var screen: ?gfx.Screen = null;

const palette = struct {
    const background: u32 = 0x000000;
    const title: u32 = 0x9CA3AF;
    const label: u32 = 0xFFFFFF;
    const hint: u32 = 0x9CA3AF;
    const accent: u32 = 0x3B82F6;
    const track: u32 = 0x1F2937;
    const status: u32 = 0xE5E7EB;
    const danger: u32 = 0xF87171;
};

const Frame = struct {
    title_y: i32,
    label_y: i32,
    label_scale: u32,
    hint_y: i32,
    count_y: i32,
    bar_x: i32,
    bar_y: i32,
    bar_w: i32,
    bar_h: i32,
};

const conf_path = wide("\\EFI\\CloudOS\\defaultboot.conf");
const env_path = wide("\\EFI\\CloudOS\\defaultboot.env");
const log_path = wide("\\EFI\\CloudOS\\defaultboot.log");
const selector_path = wide("\\EFI\\CloudOS\\defaultboot.efi");
const debian_linux_env = wide("\\EFI\\debian\\cloudos-linux.env");
const cloudos_linux_env = wide("\\EFI\\CloudOS\\cloudos-linux.env");
const debian_shim = "\\EFI\\debian\\shimx64.efi";
const cloudos_shim = "\\EFI\\CloudOS\\shimx64.efi";
const home_scan_code: u16 = 0x05;

fn show(text: []const u8) void {
    var buffer: [256:0]u16 = undefined;
    const count = std.unicode.utf8ToUtf16Le(&buffer, text) catch return;
    buffer[count] = 0;
    if (efi.system_table.con_out) |console| _ = console.outputString(buffer[0..count :0]) catch false;
}

fn initScreen() void {
    screen = gfx.Screen.init();
    if (screen) |*s| s.clear(palette.background);
}

fn statusLine(text: []const u8, color: u32) void {
    if (screen) |*s| {
        s.clear(palette.background);
        const scale: u32 = if (gfx.textWidth(text, 2) <= s.width * 15 / 16) 2 else 1;
        const width: i32 = @intCast(gfx.textWidth(text, scale));
        const whole: i32 = @intCast(s.width);
        var x: i32 = if (width < whole) @divTrunc(whole - width, 2) else 0;
        if (x < 0) x = 0;
        const y: i32 = @divTrunc(@as(i32, @intCast(s.height)) - @as(i32, @intCast(16 * scale)), 2);
        _ = s.drawText(x, y, text, scale, color);
    } else {
        show(text);
        show("\r\n");
    }
}

fn drawCentered(s: *const gfx.Screen, y: i32, text: []const u8, scale: u32, color: u32) void {
    const width: i32 = @intCast(gfx.textWidth(text, scale));
    const whole: i32 = @intCast(s.width);
    var x: i32 = if (width < whole) @divTrunc(whole - width, 2) else 0;
    if (x < 0) x = 0;
    _ = s.drawText(x, y, text, scale, color);
}

fn buildFrame(s: *const gfx.Screen, label: []const u8) Frame {
    var label_scale: u32 = 3;
    if (gfx.textWidth(label, 3) > s.width * 3 / 4) label_scale = 2;
    if (gfx.textWidth(label, 2) > s.width * 15 / 16) label_scale = 1;
    const title_h: i32 = 32;
    const label_h: i32 = @intCast(16 * label_scale);
    const hint_h: i32 = 16;
    const count_h: i32 = 32;
    const bar_h: i32 = 6;
    const total: i32 = title_h + 24 + label_h + 48 + hint_h + 40 + count_h + 28 + bar_h;
    const top: i32 = @divTrunc(@as(i32, @intCast(s.height)) - total, 2);
    const bar_w: i32 = @min(@as(i32, 420), @divTrunc(@as(i32, @intCast(s.width)) * 2, 3));
    return .{
        .title_y = top,
        .label_y = top + title_h + 24,
        .label_scale = label_scale,
        .hint_y = top + title_h + 24 + label_h + 48,
        .count_y = top + title_h + 24 + label_h + 48 + hint_h + 40,
        .bar_x = @divTrunc(@as(i32, @intCast(s.width)) - bar_w, 2),
        .bar_y = top + title_h + 24 + label_h + 48 + hint_h + 40 + count_h + 28,
        .bar_w = bar_w,
        .bar_h = bar_h,
    };
}

fn drawCountdown(conf: *const bc.Config, s: *const gfx.Screen, frame: *const Frame, remaining_ms: u32) void {
    const top = frame.count_y - 4;
    const bottom = frame.bar_y + frame.bar_h + 8;
    s.fillRect(0, top, @intCast(s.width), bottom - top, palette.background);
    const seconds: u32 = (remaining_ms + 999) / 1000;
    var line: [64]u8 = undefined;
    const text = std.fmt.bufPrint(&line, "倒数 {d} 秒", .{seconds}) catch "";
    drawCentered(s, frame.count_y, text, 2, palette.accent);
    s.fillRect(frame.bar_x, frame.bar_y, frame.bar_w, frame.bar_h, palette.track);
    if (remaining_ms > 0) {
        const fill: i32 = @intCast(@as(u64, @intCast(frame.bar_w)) * remaining_ms / conf.timeout_ms);
        if (fill > 0) s.fillRect(frame.bar_x, frame.bar_y, fill, frame.bar_h, palette.accent);
    }
}

fn homeHint(buffer: []u8, timeout_ms: u32) []const u8 {
    const seconds: u32 = (timeout_ms + 999) / 1000;
    return std.fmt.bufPrint(buffer, "{d} 秒内按 Home 键返回 CloudOS", .{seconds}) catch "按 Home 键返回 CloudOS";
}

fn renderIdle(conf: *const bc.Config, s: *const gfx.Screen, frame: *const Frame) void {
    s.clear(palette.background);
    drawCentered(s, frame.title_y, "CloudOS 默认启动", 2, palette.title);
    drawCentered(s, frame.label_y, conf.label, frame.label_scale, palette.label);
    var hint_buffer: [64]u8 = undefined;
    drawCentered(s, frame.hint_y, homeHint(&hint_buffer, conf.timeout_ms), 1, palette.hint);
    drawCountdown(conf, s, frame, conf.timeout_ms);
}

fn appendTo(root: *efi.protocol.File, name: [:0]const u16, text: []const u8) void {
    const file = root.open(name.ptr, .read_write_create, .{}) catch return;
    var size: u64 = 0;
    var scratch: [128]u8 = undefined;
    while (true) {
        const amount = file.read(&scratch) catch break;
        if (amount == 0) break;
        size += amount;
    }
    if (size > 8192) {
        _ = file.delete() catch {};
        file.close() catch {};
        const fresh = root.open(name.ptr, .read_write_create, .{}) catch return;
        defer fresh.close() catch {};
        writeAll(fresh, text) catch return;
        writeAll(fresh, "\r\n") catch return;
        fresh.flush() catch {};
        return;
    }
    defer file.close() catch {};
    file.setPosition(size) catch return;
    writeAll(file, text) catch return;
    writeAll(file, "\r\n") catch return;
    file.flush() catch {};
}

fn logRoot(root: *efi.protocol.File, text: []const u8) void {
    appendTo(root, log_path, text);
}

const Esp = struct {
    root: *efi.protocol.File,
    prefix: []const u8,
};

fn fileExists(root: *efi.protocol.File, name: [:0]const u16) bool {
    const file = root.open(name.ptr, .read, .{}) catch return false;
    file.close() catch {};
    return true;
}

fn findEsp() !Esp {
    const boot = efi.system_table.boot_services.?;
    const loaded = try boot.handleProtocol(efi.protocol.LoadedImage, efi.handle) orelse return error.NoImage;
    const handles = try boot.locateHandleBuffer(.{ .by_protocol = &efi.protocol.SimpleFileSystem.guid }) orelse return error.NoEsp;
    defer boot.freePool(@ptrCast(handles.ptr)) catch {};
    const Candidate = struct { root: *efi.protocol.File, prefix: []const u8 };
    var candidates: [8]Candidate = undefined;
    var count: usize = 0;
    var overflow = false;
    for (handles) |handle| {
        const path = try boot.handleProtocol(efi.protocol.DevicePath, handle) orelse continue;
        const candidate = io.espPrefix(path) catch continue;
        const fs = try boot.handleProtocol(efi.protocol.SimpleFileSystem, handle) orelse continue;
        const root = fs.openVolume() catch continue;
        if (!fileExists(root, selector_path)) {
            root.close() catch {};
            continue;
        }
        if (count == candidates.len) {
            overflow = true;
            root.close() catch {};
            continue;
        }
        candidates[count] = .{ .root = root, .prefix = candidate };
        count += 1;
    }
    if (overflow or count == 0) {
        for (candidates[0..count]) |candidate| candidate.root.close() catch {};
        return error.NoEsp;
    }
    var prefixes: [8][]const u8 = undefined;
    for (candidates[0..count], 0..) |candidate, index| prefixes[index] = candidate.prefix;
    const loaded_prefix: ?[]const u8 = io.espPrefix(loaded.file_path) catch null;
    const selected = io.selectEsp(prefixes[0..count], loaded_prefix) orelse {
        for (candidates[0..count]) |candidate| candidate.root.close() catch {};
        return error.NoEsp;
    };
    for (candidates[0..count], 0..) |candidate, index| {
        if (index != selected) candidate.root.close() catch {};
    }
    return .{ .root = candidates[selected].root, .prefix = candidates[selected].prefix };
}

fn logLine(text: []const u8) void {
    const esp = findEsp() catch return;
    defer esp.root.close() catch {};
    logRoot(esp.root, text);
}

fn writeAll(file: *efi.protocol.File, data: []const u8) !void {
    var done: usize = 0;
    while (done < data.len) {
        const amount = try file.write(data[done..]);
        if (amount == 0) return error.ShortWrite;
        done += amount;
    }
}

fn openForWrite(root: *efi.protocol.File, name: [:0]const u16) !*efi.protocol.File {
    return root.open(name.ptr, .read_write, .{}) catch |err| switch (err) {
        error.NotFound => root.open(name.ptr, .read_write_create, .{}),
        else => return err,
    };
}

fn writeEnvBlock(root: *efi.protocol.File, name: [:0]const u16, block: *const [1024]u8) !void {
    const file = try openForWrite(root, name);
    defer file.close() catch {};
    try file.setPosition(0);
    try writeAll(file, block);
    var extra: [1]u8 = undefined;
    if (try file.read(&extra) != 0) return error.InvalidEnv;
    try file.flush();
}

fn writeEnvValue(root: *efi.protocol.File, name: [:0]const u16, key: []const u8, value: []const u8) !void {
    var block: [1024]u8 = undefined;
    if (!bc.writeEnv(&block, key, value)) return error.InvalidEnv;
    try writeEnvBlock(root, name, &block);
}

fn readEnvBlock(root: *efi.protocol.File, name: [:0]const u16, block: *[1024]u8) !bool {
    const file = root.open(name.ptr, .read, .{}) catch |err| switch (err) {
        error.NotFound => return false,
        else => return err,
    };
    defer file.close() catch {};
    try file.setPosition(0);
    var done: usize = 0;
    while (done < block.len) {
        const amount = try file.read(block[done..]);
        if (amount == 0) return error.InvalidEnv;
        done += amount;
    }
    var extra: [1]u8 = undefined;
    if (try file.read(&extra) != 0) return error.InvalidEnv;
    return true;
}

fn pendingLinuxBoot(root: *efi.protocol.File) !bool {
    var block: [1024]u8 = undefined;
    for ([_][:0]const u16{ debian_linux_env, cloudos_linux_env }) |name| {
        const present = try readEnvBlock(root, name, &block);
        if (!present) continue;
        const armed = bc.envHasNonEmpty(&block, "next_entry") orelse return error.InvalidEnv;
        if (armed) return true;
    }
    return false;
}

fn findLinuxEnv(root: *efi.protocol.File, block: *[1024]u8) !?[:0]const u16 {
    for ([_][:0]const u16{ debian_linux_env, cloudos_linux_env }) |name| {
        if (try readEnvBlock(root, name, block)) return name;
    }
    return null;
}

fn removeFile(root: *efi.protocol.File, name: [:0]const u16) void {
    const file = root.open(name.ptr, .read_write, .{}) catch return;
    _ = file.delete() catch false;
    file.close() catch {};
}

const DevicePathBuffer = [4620]u8;

const LaunchOutcome = enum { returned };

fn loadAndStart(root: *efi.protocol.File, prefix: []const u8, utf8_path: []const u8) !void {
    _ = root;
    const boot = efi.system_table.boot_services.?;
    const name = try std.unicode.utf8ToUtf16LeAllocZ(efi.pool_allocator, utf8_path);
    defer efi.pool_allocator.free(name);
    var buffer: DevicePathBuffer = undefined;
    const target = try io.filePath(prefix, name, &buffer);
    const image = try boot.loadImage(false, efi.handle, .{ .device_path = target });
    _ = boot.startImage(image) catch |err| {
        _ = boot.unloadImage(image) catch {};
        return err;
    };
}

fn loadShim(root: *efi.protocol.File, prefix: []const u8) !LaunchOutcome {
    var last_error: anyerror = error.NoShim;
    for ([_][]const u8{ debian_shim, cloudos_shim }) |path| {
        loadAndStart(root, prefix, path) catch |err| {
            last_error = err;
            continue;
        };
        return .returned;
    }
    return last_error;
}

fn fallback(root: *efi.protocol.File, prefix: []const u8) !LaunchOutcome {
    writeEnvValue(root, env_path, "skip", "1") catch {
        removeFile(root, conf_path);
    };
    return loadShim(root, prefix);
}

fn failToCloudOS(root: *efi.protocol.File, prefix: []const u8, message: []const u8, color: u32) !LaunchOutcome {
    statusLine(message, color);
    return fallback(root, prefix);
}

fn readKey(keyboard: *efi.protocol.SimpleTextInput) !?bool {
    const key = keyboard.readKeyStroke() catch |err| switch (err) {
        error.NotReady => return null,
        else => return err,
    };
    if (key.scan_code == home_scan_code) return true;
    return false;
}

fn waitForHomeOrTimeout(root: *efi.protocol.File, prefix: []const u8, conf: *const bc.Config, frame: *const Frame) !bool {
    const boot = efi.system_table.boot_services.?;
    const keyboard = efi.system_table.con_in;
    var remaining: u32 = conf.timeout_ms;
    var shown_seconds: u32 = std.math.maxInt(u32);
    var line: [160]u8 = undefined;
    while (remaining > 0) {
        const seconds = (remaining + 999) / 1000;
        if (seconds != shown_seconds) {
            shown_seconds = seconds;
            if (screen) |*s| {
                drawCountdown(conf, s, frame, remaining);
            } else {
                const text = std.fmt.bufPrint(&line, "\r倒数 {d} 秒...        ", .{seconds}) catch "";
                show(text);
            }
        }
        if (keyboard) |input| {
            if (try readKey(input)) |home| {
                if (home) {
                    if (screen == null) show("\r\n");
                    return true;
                }
            }
        }
        const step: u32 = @min(remaining, 100);
        boot.stall(step * 1000) catch {};
        remaining -= step;
    }
    if (screen) |*s| {
        drawCountdown(conf, s, frame, 0);
    } else {
        show("\r\n");
    }
    _ = root;
    _ = prefix;
    return false;
}

fn run() !LaunchOutcome {
    initScreen();
    logLine("run: start");
    const esp = findEsp() catch |err| {
        logLine("run: NoEsp");
        return err;
    };
    const root = esp.root;
    const prefix = esp.prefix;
    defer root.close() catch {};
    logRoot(root, "run: root ok");

    var raw: [2048]u8 = undefined;
    const count = io.readFile(root, conf_path, &raw) catch |err| {
        logRoot(root, "run: conf read failed");
        var message: [160]u8 = undefined;
        const text = std.fmt.bufPrint(&message, "CloudOS：默认启动配置不可用（{s}）", .{@errorName(err)}) catch "CloudOS：默认启动配置不可用";
        statusLine(text, palette.danger);
        return fallback(root, prefix);
    };
    logRoot(root, "run: conf read ok");
    const conf = bc.parse(raw[0..count]) catch |err| {
        logRoot(root, "run: conf parse failed");
        var message: [160]u8 = undefined;
        const text = std.fmt.bufPrint(&message, "CloudOS：默认启动配置无效（{s}）", .{@errorName(err)}) catch "CloudOS：默认启动配置无效";
        statusLine(text, palette.danger);
        return fallback(root, prefix);
    };
    logRoot(root, "run: conf parse ok");

    const pending = pendingLinuxBoot(root) catch |err| {
        logRoot(root, "run: pending boot read failed");
        logRoot(root, @errorName(err));
        return failToCloudOS(root, prefix, "CloudOS：一次性启动选择器无法读取，正在进入 CloudOS", palette.danger);
    };
    if (pending) {
        logRoot(root, "run: pending linux boot");
        return failToCloudOS(root, prefix, "CloudOS：存在一次性启动请求，正在进入 CloudOS", palette.danger);
    }
    logRoot(root, "run: no pending boot");

    var frame: Frame = undefined;
    if (screen) |*s| {
        frame = buildFrame(s, conf.label);
        renderIdle(&conf, s, &frame);
    } else {
        show("CloudOS 默认启动\r\n");
        show(conf.label);
        var hint_buffer: [64]u8 = undefined;
        show("\r\n");
        show(homeHint(&hint_buffer, conf.timeout_ms));
        show("\r\n");
    }
    logRoot(root, if (efi.system_table.con_in != null) "run: countdown with keyboard" else "run: countdown without keyboard");
    if (try waitForHomeOrTimeout(root, prefix, &conf, &frame)) {
        logRoot(root, "run: home pressed");
        return failToCloudOS(root, prefix, "正在返回 CloudOS...", palette.status);
    }
    logRoot(root, "run: countdown done");

    switch (conf.kind) {
        .windows => {
            logRoot(root, "run: branch windows");
            var loader: [160]u8 = undefined;
            const loader_path = bc.windowsLoaderPath(&conf, &loader) catch return fallback(root, prefix);
            statusLine("正在启动 Windows...", palette.status);
            loadAndStart(root, prefix, loader_path) catch |err| {
                logRoot(root, "run: windows load failed");
                var message: [160]u8 = undefined;
                const text = std.fmt.bufPrint(&message, "CloudOS：Windows 加载器启动失败（{s}）", .{@errorName(err)}) catch "CloudOS：Windows 加载器启动失败";
                statusLine(text, palette.danger);
                return fallback(root, prefix);
            };
            return failToCloudOS(root, prefix, "CloudOS：Windows 加载器已返回，正在进入 CloudOS", palette.danger);
        },
        .linux => {
            logRoot(root, "run: branch linux");
            if (conf.cmdline.len > 0) {
                var start_line: [160]u8 = undefined;
                const start_text = std.fmt.bufPrint(&start_line, "正在启动 {s}...", .{conf.label}) catch "正在启动 Linux...";
                statusLine(start_text, palette.status);
                linuxstub.boot(root, prefix, &conf) catch |err| {
                    logRoot(root, "run: linux direct boot failed");
                    logRoot(root, @errorName(err));
                };
            }
            var menu_buffer: [96]u8 = undefined;
            const menu = bc.linuxMenuId(&conf, &menu_buffer) catch return fallback(root, prefix);
            var env_block: [1024]u8 = undefined;
            const linux_env = (try findLinuxEnv(root, &env_block)) orelse
                return failToCloudOS(root, prefix, "CloudOS：Linux 启动环境缺失，正在进入 CloudOS", palette.danger);
            logRoot(root, "run: linux env found");
            try writeEnvValue(root, linux_env, "next_entry", menu);
            logRoot(root, "run: linux next_entry written");
            try writeEnvValue(root, env_path, "skip", "1");
            logRoot(root, "run: skip written");
            const outcome = loadShim(root, prefix) catch |err| {
                logRoot(root, "run: linux shim failed");
                var message: [160]u8 = undefined;
                const text = std.fmt.bufPrint(&message, "CloudOS：Linux 加载器启动失败（{s}）", .{@errorName(err)}) catch "CloudOS：Linux 加载器启动失败";
                statusLine(text, palette.danger);
                return fallback(root, prefix);
            };
            logRoot(root, "run: linux shim started");
            return outcome;
        },
    }
}

pub fn main() void {
    _ = run() catch |failure| {
        var line: [96]u8 = undefined;
        const message = std.fmt.bufPrint(&line, "fatal: {s}", .{@errorName(failure)}) catch "fatal";
        logLine(message);
        var banner: [160]u8 = undefined;
        const text = std.fmt.bufPrint(&banner, "CloudOS 默认启动已停止：{s}", .{@errorName(failure)}) catch "CloudOS 默认启动已停止";
        statusLine(text, palette.danger);
        if (fallbackToCloudOS()) return;
        efi.system_table.runtime_services.resetSystem(.shutdown, .success, null);
    };
}

fn fallbackToCloudOS() bool {
    const esp = findEsp() catch return false;
    defer esp.root.close() catch {};
    _ = fallback(esp.root, esp.prefix) catch return false;
    return true;
}
