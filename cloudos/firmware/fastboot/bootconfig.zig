const std = @import("std");
const Sha256 = std.crypto.hash.sha2.Sha256;

pub const Kind = enum { windows, linux };
pub const Mode = enum { restore, persist };
pub const Slot = enum { v0, v1 };

pub const Config = struct {
    kind: Kind,
    instance: [32]u8,
    pool: [32]u8 = [_]u8{'0'} ** 32,
    mode: Mode,
    slot: Slot,
    timeout_ms: u32 = 3000,
    label: []const u8 = "default system",
    cmdline: []const u8 = "",
};

pub const ParseError = error{
    InvalidFormat,
    BadChecksum,
    MissingChecksum,
    UnknownKey,
    DuplicateKey,
    MissingField,
    InvalidValue,
};

pub const env_header = "# GRUB Environment Block\n";

fn hexDigit(char: u8) ?u8 {
    return switch (char) {
        '0'...'9' => char - '0',
        'a'...'f' => char - 'a' + 10,
        else => null,
    };
}

fn parseID(text: []const u8) ?[32]u8 {
    if (text.len != 32) return null;
    var out: [32]u8 = undefined;
    for (text, 0..) |char, index| {
        if (hexDigit(char) == null) return null;
        out[index] = char;
    }
    return out;
}

fn nonzero(id: *const [32]u8) bool {
    for (id) |value| if (value != '0') return true;
    return false;
}

fn validLabel(text: []const u8) bool {
    if (text.len == 0 or text.len > 96 or !std.unicode.utf8ValidateSlice(text)) return false;
    for (text) |char| {
        if (char < 0x20 or char == 0x7f) return false;
    }
    return true;
}

fn validCmdline(text: []const u8) bool {
    if (text.len == 0 or text.len > 512) return false;
    for (text) |char| {
        if (char < 0x20 or char > 0x7e) return false;
    }
    return true;
}

pub fn parse(text: []const u8) ParseError!Config {
    if (text.len < 32 or text.len > 2048) return error.InvalidFormat;
    var version_seen = false;
    var kind: ?Kind = null;
    var instance: ?[32]u8 = null;
    var pool: ?[32]u8 = null;
    var mode: ?Mode = null;
    var slot: ?Slot = null;
    var timeout: ?u32 = null;
    var label: ?[]const u8 = null;
    var cmdline: ?[]const u8 = null;
    var checksum: ?[]const u8 = null;
    var pos: usize = 0;
    while (pos < text.len) {
        if (checksum != null) return error.InvalidFormat;
        const end = std.mem.indexOfScalarPos(u8, text, pos, '\n') orelse text.len;
        const line = std.mem.trimRight(u8, text[pos..end], "\r");
        if (line.len == 0) return error.InvalidFormat;
        if (std.mem.startsWith(u8, line, "check=")) {
            const value = line["check=".len..];
            if (value.len != 64) return error.InvalidFormat;
            var digest: [32]u8 = undefined;
            Sha256.hash(text[0..pos], &digest, .{});
            const expected = std.fmt.bytesToHex(digest, .lower);
            if (!std.mem.eql(u8, &expected, value)) return error.BadChecksum;
            checksum = value;
        } else {
            const separator = std.mem.indexOfScalar(u8, line, '=') orelse return error.InvalidFormat;
            const key = line[0..separator];
            const value = line[separator + 1 ..];
            if (key.len == 0 or value.len == 0) return error.InvalidFormat;
            if (std.mem.eql(u8, key, "version")) {
                if (version_seen) return error.DuplicateKey;
                version_seen = true;
                if (!std.mem.eql(u8, value, "1")) return error.InvalidValue;
            } else if (std.mem.eql(u8, key, "kind")) {
                if (kind != null) return error.DuplicateKey;
                kind = if (std.mem.eql(u8, value, "windows")) .windows else if (std.mem.eql(u8, value, "linux")) .linux else return error.InvalidValue;
            } else if (std.mem.eql(u8, key, "instance")) {
                if (instance != null) return error.DuplicateKey;
                instance = parseID(value) orelse return error.InvalidValue;
                if (!nonzero(&instance.?)) return error.InvalidValue;
            } else if (std.mem.eql(u8, key, "pool")) {
                if (pool != null) return error.DuplicateKey;
                pool = parseID(value) orelse return error.InvalidValue;
            } else if (std.mem.eql(u8, key, "slot")) {
                if (slot != null) return error.DuplicateKey;
                if (std.mem.eql(u8, value, "v0") or std.mem.eql(u8, value, "V0")) {
                    slot = .v0;
                } else if (std.mem.eql(u8, value, "v1") or std.mem.eql(u8, value, "V1")) {
                    slot = .v1;
                } else return error.InvalidValue;
            } else if (std.mem.eql(u8, key, "mode")) {
                if (mode != null) return error.DuplicateKey;
                mode = if (std.mem.eql(u8, value, "restore")) .restore else if (std.mem.eql(u8, value, "persist")) .persist else return error.InvalidValue;
            } else if (std.mem.eql(u8, key, "timeout_ms")) {
                if (timeout != null) return error.DuplicateKey;
                const parsed = std.fmt.parseInt(u32, value, 10) catch return error.InvalidValue;
                if (parsed < 100 or parsed > 10000) return error.InvalidValue;
                timeout = parsed;
            } else if (std.mem.eql(u8, key, "label")) {
                if (label != null) return error.DuplicateKey;
                if (!validLabel(value)) return error.InvalidValue;
                label = value;
            } else if (std.mem.eql(u8, key, "cmdline")) {
                if (cmdline != null) return error.DuplicateKey;
                if (!validCmdline(value)) return error.InvalidValue;
                cmdline = value;
            } else {
                return error.UnknownKey;
            }
        }
        pos = if (end < text.len) end + 1 else text.len;
    }
    if (checksum == null) return error.MissingChecksum;
    if (!version_seen) return error.MissingField;
    const resolved_kind = kind orelse return error.MissingField;
    const resolved_mode = mode orelse return error.MissingField;
    const resolved_slot = slot orelse return error.MissingField;
    const resolved_instance = instance orelse return error.MissingField;
    var resolved_pool = [_]u8{'0'} ** 32;
    if (resolved_kind == .windows) {
        resolved_pool = pool orelse return error.MissingField;
        if (!nonzero(&resolved_pool)) return error.InvalidValue;
        if (resolved_mode != .persist) return error.InvalidValue;
    } else if (pool) |value| {
        resolved_pool = value;
    }
    return Config{
        .kind = resolved_kind,
        .instance = resolved_instance,
        .pool = resolved_pool,
        .mode = resolved_mode,
        .slot = resolved_slot,
        .timeout_ms = timeout orelse 3000,
        .label = label orelse "default system",
        .cmdline = cmdline orelse "",
    };
}

pub fn render(config: Config, label: []const u8, output: []u8) ParseError![]u8 {
    if (!validLabel(label)) return error.InvalidValue;
    if (parseID(config.instance[0..]) == null or !nonzero(&config.instance)) return error.InvalidValue;
    if (parseID(config.pool[0..]) == null) return error.InvalidValue;
    const timeout = if (config.timeout_ms == 0) 3000 else config.timeout_ms;
    if (timeout < 100 or timeout > 10000) return error.InvalidValue;
    if (config.kind == .windows) {
        if (parseID(config.pool[0..]) == null or !nonzero(&config.pool) or config.mode != .persist or config.cmdline.len != 0) return error.InvalidValue;
    } else if (config.cmdline.len > 0 and !validCmdline(config.cmdline)) {
        return error.InvalidValue;
    }
    const kind = if (config.kind == .windows) "windows" else "linux";
    const slot = if (config.kind == .windows) (if (config.slot == .v0) "V0" else "V1") else (if (config.slot == .v0) "v0" else "v1");
    const mode = if (config.mode == .restore) "restore" else "persist";
    const body = std.fmt.bufPrint(output, "version=1\nkind={s}\ninstance={s}\npool={s}\nslot={s}\nmode={s}\ntimeout_ms={d}\nlabel={s}\n", .{
        kind, config.instance[0..], config.pool[0..], slot, mode, timeout, label,
    }) catch return error.InvalidFormat;
    var length = body.len;
    if (config.kind == .linux and config.cmdline.len > 0) {
        const cmdline = std.fmt.bufPrint(output[length..], "cmdline={s}\n", .{config.cmdline}) catch return error.InvalidFormat;
        length += cmdline.len;
    }
    var digest: [32]u8 = undefined;
    Sha256.hash(output[0..length], &digest, .{});
    const check = std.fmt.bytesToHex(digest, .lower);
    const tail = std.fmt.bufPrint(output[length..], "check={s}\n", .{check}) catch return error.InvalidFormat;
    return output[0 .. length + tail.len];
}

pub fn windowsLoaderPath(config: *const Config, output: []u8) ![]const u8 {
    if (config.kind != .windows) return error.InvalidKind;
    return std.fmt.bufPrint(output, "\\EFI\\CloudOS\\Instances\\{s}\\{s}\\bootmgfw.efi", .{ config.pool[0..], config.instance[0..] });
}

pub fn linuxMenuId(config: *const Config, output: *[96]u8) ![]const u8 {
    if (config.kind != .linux) return error.InvalidKind;
    const slot = if (config.slot == .v0) "v0" else "v1";
    const mode = if (config.mode == .restore) "restore" else "persist";
    return std.fmt.bufPrint(output, "cloudos-linux-{s}-{s}-{s}", .{ config.instance[0..], slot, mode });
}

pub fn linuxStagedFile(config: *const Config, leaf: []const u8, output: []u8) ![]const u8 {
    if (config.kind != .linux or leaf.len == 0) return error.InvalidKind;
    const slot = if (config.slot == .v0) "v0" else "v1";
    const mode = if (config.mode == .restore) "restore" else "persist";
    return std.fmt.bufPrint(output, "\\EFI\\CloudOS\\Instances\\{s}\\linux\\{s}-{s}\\{s}", .{ config.instance[0..], slot, mode, leaf });
}

pub fn writeEnv(buffer: *[1024]u8, key: []const u8, value: []const u8) bool {
    if (key.len == 0 or value.len == 0) return false;
    const total = env_header.len + key.len + 1 + value.len + 1;
    if (total > buffer.len) return false;
    for (key) |char| if (!(char >= 'a' and char <= 'z' or char == '_')) return false;
    for (value) |char| if (char < 0x20 or char > 0x7e) return false;
    @memset(buffer, '#');
    @memcpy(buffer[0..env_header.len], env_header);
    var pos = env_header.len;
    @memcpy(buffer[pos..][0..key.len], key);
    pos += key.len;
    buffer[pos] = '=';
    pos += 1;
    @memcpy(buffer[pos..][0..value.len], value);
    pos += value.len;
    buffer[pos] = '\n';
    return true;
}

pub fn envMatches(buffer: *const [1024]u8, key: []const u8, value: []const u8) bool {
    if (!std.mem.startsWith(u8, buffer[0..], env_header)) return false;
    const line_end = env_header.len + key.len + 1 + value.len;
    if (line_end + 1 > buffer.len) return false;
    if (!std.mem.eql(u8, buffer[env_header.len..][0..key.len], key)) return false;
    if (buffer[env_header.len + key.len] != '=') return false;
    if (!std.mem.eql(u8, buffer[env_header.len + key.len + 1 ..][0..value.len], value)) return false;
    return buffer[line_end] == '\n';
}

pub fn envRead(buffer: *const [1024]u8, key: []const u8, output: []u8) ?[]const u8 {
    if (!std.mem.startsWith(u8, buffer[0..], env_header)) return null;
    var pos = env_header.len;
    while (pos < buffer.len) {
        const end = std.mem.indexOfScalarPos(u8, buffer[0..], pos, '\n') orelse break;
        const line = buffer[pos..end];
        if (line.len > key.len and line[key.len] == '=' and std.mem.eql(u8, line[0..key.len], key)) {
            const value = line[key.len + 1 ..];
            if (value.len > output.len) return null;
            @memcpy(output[0..value.len], value);
            return output[0..value.len];
        }
        pos = end + 1;
    }
    return null;
}

pub fn envHasNonEmpty(buffer: *const [1024]u8, key: []const u8) ?bool {
    if (key.len == 0 or !std.mem.startsWith(u8, buffer[0..], env_header)) return null;
    var pos = env_header.len;
    while (pos < buffer.len) {
        const end = std.mem.indexOfScalarPos(u8, buffer[0..], pos, '\n') orelse {
            return if (buffer[pos] == '#') false else null;
        };
        const line = buffer[pos..end];
        if (line.len == 0) return null;
        if (line[0] != '#') {
            const separator = std.mem.indexOfScalar(u8, line, '=') orelse return null;
            if (separator == 0) return null;
            if (std.mem.eql(u8, line[0..separator], key)) return line[separator + 1 ..].len != 0;
        }
        pos = end + 1;
    }
    return false;
}
