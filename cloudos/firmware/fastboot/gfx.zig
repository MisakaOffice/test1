const std = @import("std");
const efi = std.os.uefi;

const font_data = @embedFile("font16.bin");

const Range = struct { lo: u21, hi: u21, base: u32 };
const ranges = [_]Range{
    .{ .lo = 0x0020, .hi = 0x007E, .base = 0 },
    .{ .lo = 0x00A0, .hi = 0x00FF, .base = 95 },
    .{ .lo = 0x2000, .hi = 0x206F, .base = 191 },
    .{ .lo = 0x3000, .hi = 0x303F, .base = 303 },
    .{ .lo = 0x4E00, .hi = 0x9FFF, .base = 367 },
    .{ .lo = 0xFF00, .hi = 0xFFEF, .base = 21359 },
};

fn glyphIndex(cp: u21) ?u32 {
    for (ranges) |range| {
        if (cp >= range.lo and cp <= range.hi) return range.base + cp - range.lo;
    }
    return null;
}

pub const PixelFormat = enum { bgrx, rgrb, bitmask };

pub const Screen = struct {
    width: u32,
    height: u32,
    stride: u32,
    format: PixelFormat,
    fb: [*]volatile u32,
    red_mask: u32,
    green_mask: u32,
    blue_mask: u32,

    pub fn init() ?Screen {
        const boot = efi.system_table.boot_services orelse return null;
        const gop = (boot.locateProtocol(efi.protocol.GraphicsOutput, null) catch return null) orelse return null;
        const info = gop.mode.info;
        const base = gop.mode.frame_buffer_base;
        if (base == 0) return null;
        const width = info.horizontal_resolution;
        const height = info.vertical_resolution;
        const stride = info.pixels_per_scan_line;
        if (width == 0 or height == 0 or stride < width or width > 8192 or height > 8192) return null;
        const format: PixelFormat = switch (info.pixel_format) {
            .red_green_blue_reserved_8_bit_per_color => .bgrx,
            .blue_green_red_reserved_8_bit_per_color => .rgrb,
            .bit_mask => .bitmask,
            else => return null,
        };
        if (format == .bitmask and (info.pixel_information.red_mask == 0 or info.pixel_information.green_mask == 0 or
            info.pixel_information.blue_mask == 0))
        {
            return null;
        }
        const fb: [*]volatile u32 = @ptrFromInt(base);
        return .{
            .width = width,
            .height = height,
            .stride = stride,
            .format = format,
            .fb = fb,
            .red_mask = info.pixel_information.red_mask,
            .green_mask = info.pixel_information.green_mask,
            .blue_mask = info.pixel_information.blue_mask,
        };
    }

    fn packMask(value: u32, mask: u32) u32 {
        if (mask == 0) return 0;
        const shift: u5 = @intCast(@ctz(mask));
        const max = mask >> shift;
        const scaled = (value * max + 127) / 255;
        return (scaled << shift) & mask;
    }

    fn pack(self: *const Screen, rgb: u32) u32 {
        const red = (rgb >> 16) & 0xFF;
        const green = (rgb >> 8) & 0xFF;
        const blue = rgb & 0xFF;
        return switch (self.format) {
            .bgrx => (red << 16) | (green << 8) | blue,
            .rgrb => (blue << 16) | (green << 8) | red,
            .bitmask => packMask(red, self.red_mask) | packMask(green, self.green_mask) | packMask(blue, self.blue_mask),
        };
    }

    pub fn fillRect(self: *const Screen, x: i32, y: i32, w: i32, h: i32, rgb: u32) void {
        if (w <= 0 or h <= 0) return;
        var x0: i32 = x;
        var y0: i32 = y;
        var x1: i32 = x + w;
        var y1: i32 = y + h;
        if (x0 < 0) x0 = 0;
        if (y0 < 0) y0 = 0;
        if (x1 > @as(i32, @intCast(self.width))) x1 = @intCast(self.width);
        if (y1 > @as(i32, @intCast(self.height))) y1 = @intCast(self.height);
        if (x0 >= x1 or y0 >= y1) return;
        const value = self.pack(rgb);
        var row: i32 = y0;
        while (row < y1) : (row += 1) {
            const start = @as(usize, @intCast(row)) * self.stride + @as(usize, @intCast(x0));
            const end = start + @as(usize, @intCast(x1 - x0));
            var px: usize = start;
            while (px < end) : (px += 1) self.fb[px] = value;
        }
    }

    pub fn clear(self: *const Screen, rgb: u32) void {
        self.fillRect(0, 0, @intCast(self.width), @intCast(self.height), rgb);
    }

    fn drawGlyph(self: *const Screen, x: i32, y: i32, glyph: u32, scale: u32, rgb: u32) void {
        const offset = glyph * 32;
        if (offset + 32 > font_data.len) return;
        const value = self.pack(rgb);
        var row: u32 = 0;
        while (row < 16) : (row += 1) {
            const bits = (@as(u16, font_data[offset + row * 2]) << 8) | font_data[offset + row * 2 + 1];
            if (bits == 0) continue;
            var col: u32 = 0;
            while (col < 16) : (col += 1) {
                if (bits & (@as(u16, 1) << @intCast(15 - col)) == 0) continue;
                const px0 = x + @as(i32, @intCast(col * scale));
                const py0 = y + @as(i32, @intCast(row * scale));
                var dy: u32 = 0;
                while (dy < scale) : (dy += 1) {
                    var dx: u32 = 0;
                    while (dx < scale) : (dx += 1) {
                        const px = px0 + @as(i32, @intCast(dx));
                        const py = py0 + @as(i32, @intCast(dy));
                        if (px < 0 or py < 0) continue;
                        const ux: usize = @intCast(px);
                        const uy: usize = @intCast(py);
                        if (ux >= self.width or uy >= self.height) continue;
                        self.fb[uy * self.stride + ux] = value;
                    }
                }
            }
        }
    }

    fn drawMissing(self: *const Screen, x: i32, y: i32, scale: u32, rgb: u32) void {
        const line = @max(1, scale);
        self.fillRect(x + @as(i32, @intCast(2 * scale)), y + @as(i32, @intCast(2 * scale)), @as(i32, @intCast(12 * scale)), @as(i32, @intCast(line)), rgb);
        self.fillRect(x + @as(i32, @intCast(2 * scale)), y + @as(i32, @intCast(13 * scale)), @as(i32, @intCast(12 * scale)), @as(i32, @intCast(line)), rgb);
        self.fillRect(x + @as(i32, @intCast(2 * scale)), y + @as(i32, @intCast(2 * scale)), @as(i32, @intCast(line)), @as(i32, @intCast(12 * scale)), rgb);
        self.fillRect(x + @as(i32, @intCast(13 * scale)), y + @as(i32, @intCast(2 * scale)), @as(i32, @intCast(line)), @as(i32, @intCast(12 * scale)), rgb);
    }

    pub fn drawText(self: *const Screen, x: i32, y: i32, text: []const u8, scale: u32, rgb: u32) i32 {
        var pen = x;
        const view = std.unicode.Utf8View.init(text) catch return x;
        var iterator = view.iterator();
        while (iterator.nextCodepoint()) |cp| {
            if (glyphIndex(cp)) |glyph| {
                self.drawGlyph(pen, y, glyph, scale, rgb);
            } else if (cp != ' ') {
                self.drawMissing(pen, y, scale, rgb);
            }
            const advance: i32 = if (cp < 0x80) 8 else 16;
            pen += advance * @as(i32, @intCast(scale));
        }
        return pen - x;
    }
};

pub fn textWidth(text: []const u8, scale: u32) u32 {
    var width: u32 = 0;
    const view = std.unicode.Utf8View.init(text) catch return 0;
    var iterator = view.iterator();
    while (iterator.nextCodepoint()) |cp| {
        width += (if (cp < 0x80) @as(u32, 8) else @as(u32, 16)) * scale;
    }
    return width;
}
