"""Record one Windows-host VMware console attempt for the factory Logo gate."""

import argparse
import ctypes as ct
import hashlib
import io
import json
import os
import queue
import re
import stat
import subprocess
import sys
import threading
import time
from concurrent.futures import ThreadPoolExecutor
from ctypes import wintypes as wt
from pathlib import Path


MS = 1_000_000
SECOND = 1000 * MS
PNG_SIGNATURE = b"\x89PNG\r\n\x1a\n"
PNG_HEADER = PNG_SIGNATURE + b"\x00\x00\x00\x0dIHDR"
PNG_END = b"\x00\x00\x00\x00IEND\xaeB`\x82"
MAX_FRAME_BYTES = 32 << 20
MAX_PIXELS = 3840 * 2160
MAX_FRAMES = 10_000
MAX_CLICK_NS = 2 * SECOND
WDA_EXCLUDEFROMCAPTURE = 0x11
WS_EX_LAYERED = 0x80000


class CaptureError(RuntimeError):
    pass


def need(condition, message):
    if not condition:
        raise CaptureError(message)


def exact_window(windows, title, verify):
    matches = [handle for handle, current in windows if current == title]
    need(len(matches) == 1, f"Expected one exact top-level window titled {title!r}; found {len(matches)}")
    need(verify(matches[0]), "The exact window is not owned by VMware Workstation or Player")
    return matches[0]


def dimensions(rect):
    return rect[2] - rect[0], rect[3] - rect[1]


def contains(outer, inner):
    return outer[0] <= inner[0] < inner[2] <= outer[2] and outer[1] <= inner[1] < inner[3] <= outer[3]


def intersects(left, right):
    return left[0] < right[2] and right[0] < left[2] and left[1] < right[3] and right[1] < left[3]


def window_crop(size, bounds, console):
    origins = {rect for rect in bounds if dimensions(rect) == size}
    need(len(origins) == 1, "WGC frame size does not identify an unambiguous window origin")
    outer = origins.pop()
    need(contains(outer, console), "VMware console client rect is not contained in the captured window")
    return tuple(value - outer[index % 2] for index, value in enumerate(console))


def guard_screen(window, above, foreground, on_screen):
    need(foreground, "The verified VMware window is not in the foreground")
    need(on_screen, "The full VMware window must fit on one physical monitor")
    need(not any(intersects(window, other) for other in above),
         "Another window overlaps the verified VMware window")


def attestable_overlap(affinity, layered):
    return affinity == WDA_EXCLUDEFROMCAPTURE or (affinity == 0 and layered)


def check_click(click):
    elapsed = click["upperNs"] - click["lowerNs"]
    utc_elapsed = click["utcAfterNs"] - click["utcBeforeNs"]
    need(0 <= elapsed <= MAX_CLICK_NS and 0 <= utc_elapsed <= MAX_CLICK_NS and abs(elapsed - utc_elapsed) <= 50 * MS,
         "Pointer click has an unusable host clock bracket")


def run_pointer(argv, timeout):
    lower = time.perf_counter_ns()
    utc_before = time.time_ns()
    try:
        subprocess.run(argv, shell=False, check=True, timeout=timeout, stdin=subprocess.DEVNULL)
    except (OSError, subprocess.SubprocessError) as error:
        raise CaptureError("Pointer command failed or timed out; the guest may already have received the click") from error
    utc_after = time.time_ns()
    upper = time.perf_counter_ns()
    click = {"lowerNs": lower, "upperNs": upper, "utcBeforeNs": utc_before, "utcAfterNs": utc_after}
    check_click(click)
    return click


class Archive:
    def __init__(self, directory, run_id, attempt_id, mode, title, *, max_bytes, max_gap_ns, diagnostic=False):
        directory.mkdir()
        (directory / "frames").mkdir()
        self.directory = directory
        self.manifest = {"schemaVersion": 1, "runId": run_id, "attemptId": attempt_id, "mode": mode,
                         "vmTitle": title, "clock": "host-perf-counter-ns", "click": None, "frames": [], "closed": False}
        self.max_bytes = max_bytes
        self.max_gap_ns = max_gap_ns
        self.diagnostic = diagnostic
        self.bytes_written = 0
        self.images = {}
        self.last_pixel_hash = None
        self.last_image = None

    @property
    def frames(self):
        return self.manifest["frames"]

    def append(self, lower, upper, pixels, encode, size=None):
        sequence = len(self.frames)
        need(sequence < MAX_FRAMES, "Frame count limit reached")
        need(0 < lower <= upper, "Invalid frame time bracket")
        if not self.diagnostic:
            need(upper - lower <= self.max_gap_ns, "Invalid frame time bracket")
        if sequence and not self.diagnostic:
            last = self.frames[-1]
            need(last["upperNs"] <= lower and last["lowerNs"] < lower and upper - last["lowerNs"] <= self.max_gap_ns,
                 "Frame intervals overlap, regress, or exceed the continuity budget")
        pixel_hash = size, hashlib.sha256(pixels).digest()
        if pixel_hash == self.last_pixel_hash:
            image = self.last_image
        else:
            png = encode()
            need(len(png) > 45 and png.startswith(PNG_HEADER) and png.endswith(PNG_END), "PNG encoder returned an invalid image")
            need(len(png) <= MAX_FRAME_BYTES and self.bytes_written + len(png) <= self.max_bytes, "PNG disk budget exhausted")
            relative = f"frames/{sequence:06d}.png"
            with (self.directory / relative).open("xb") as stream:
                need(stream.write(png) == len(png), "Could not write a complete PNG")
            digest = hashlib.sha256(png).hexdigest()
            image = {"file": relative, "sha256": digest}
            self.images[relative] = (len(png), digest)
            self.bytes_written += len(png)
            self.last_pixel_hash, self.last_image = pixel_hash, image
        self.frames.append({"seq": sequence, "lowerNs": lower, "upperNs": upper, **image})

    def finish(self, click, *, complete=True):
        if complete:
            need(not self.diagnostic, "A WGC diagnostic archive cannot be published as timed evidence")
            need(len(self.frames) >= 4 and click is not None, "Capture is too short or has no recorded click")
            check_click(click)
            need(self.frames[0]["upperNs"] < click["lowerNs"] and self.frames[-2]["lowerNs"] > click["upperNs"],
                 "Capture must include a pre-click frame and at least two post-click frames")
            for relative, (length, digest) in self.images.items():
                path = self.directory / relative
                info = path.lstat()
                need(stat.S_ISREG(info.st_mode) and info.st_nlink == 1 and info.st_size == length
                     and not getattr(info, "st_file_attributes", 0) & stat.FILE_ATTRIBUTE_REPARSE_POINT,
                     f"PNG file identity or length changed: {relative}")
                with path.open("rb") as stream:
                    need(hashlib.sha256(stream.read(length + 1)).hexdigest() == digest, f"PNG changed on disk: {relative}")
        self.manifest.update(click=click, closed=complete)
        temporary = self.directory / "capture.json.tmp"
        with temporary.open("x", encoding="utf-8", newline="\n") as stream:
            json.dump(self.manifest, stream, separators=(",", ":"), ensure_ascii=False)
            stream.write("\n")
            stream.flush()
            os.fsync(stream.fileno())
        temporary.rename(self.directory / "capture.json")


class MONITORINFO(ct.Structure):
    _fields_ = [("cbSize", wt.DWORD), ("rcMonitor", wt.RECT), ("rcWork", wt.RECT), ("dwFlags", wt.DWORD)]


class Win32:
    def __init__(self):
        need(sys.platform == "win32", "Capture requires an interactive Windows host")
        user32 = ct.WinDLL("user32", use_last_error=True)
        dwmapi = ct.WinDLL("dwmapi", use_last_error=True)
        kernel32 = ct.WinDLL("kernel32", use_last_error=True)
        self.enum_callback = ct.WINFUNCTYPE(wt.BOOL, wt.HWND, wt.LPARAM)
        rect_ptr, point_ptr = ct.POINTER(wt.RECT), ct.POINTER(wt.POINT)
        dword_ptr = ct.POINTER(wt.DWORD)
        for library, bindings in (
            (user32, {
                "SetThreadDpiAwarenessContext": (wt.HANDLE, wt.HANDLE),
                "EnumWindows": (wt.BOOL, self.enum_callback, wt.LPARAM),
                "EnumChildWindows": (wt.BOOL, wt.HWND, self.enum_callback, wt.LPARAM),
                "GetWindowTextLengthW": (ct.c_int, wt.HWND),
                "GetWindowTextW": (ct.c_int, wt.HWND, wt.LPWSTR, ct.c_int),
                "GetClassNameW": (ct.c_int, wt.HWND, wt.LPWSTR, ct.c_int),
                "IsWindowVisible": (wt.BOOL, wt.HWND), "IsIconic": (wt.BOOL, wt.HWND),
                "GetWindowThreadProcessId": (wt.DWORD, wt.HWND, dword_ptr),
                "GetAncestor": (wt.HWND, wt.HWND, wt.UINT), "GetParent": (wt.HWND, wt.HWND),
                "GetForegroundWindow": (wt.HWND,), "SetForegroundWindow": (wt.BOOL, wt.HWND),
                "ShowWindow": (wt.BOOL, wt.HWND, ct.c_int), "GetWindow": (wt.HWND, wt.HWND, wt.UINT),
                "GetClientRect": (wt.BOOL, wt.HWND, rect_ptr), "GetWindowRect": (wt.BOOL, wt.HWND, rect_ptr),
                "GetWindowDisplayAffinity": (wt.BOOL, wt.HWND, dword_ptr),
                "GetWindowLongW": (wt.LONG, wt.HWND, ct.c_int),
                "ClientToScreen": (wt.BOOL, wt.HWND, point_ptr),
                "MonitorFromRect": (wt.HMONITOR, rect_ptr, wt.DWORD),
                "GetMonitorInfoW": (wt.BOOL, wt.HMONITOR, ct.POINTER(MONITORINFO)),
            }),
            (dwmapi, {"DwmGetWindowAttribute": (ct.c_long, wt.HWND, wt.DWORD, wt.LPVOID, wt.DWORD)}),
            (kernel32, {
                "OpenProcess": (wt.HANDLE, wt.DWORD, wt.BOOL, wt.DWORD),
                "QueryFullProcessImageNameW": (wt.BOOL, wt.HANDLE, wt.DWORD, wt.LPWSTR, dword_ptr),
                "CloseHandle": (wt.BOOL, wt.HANDLE),
            }),
        ):
            for name, (result, *args) in bindings.items():
                function = getattr(library, name)
                function.restype, function.argtypes = result, args
                setattr(self, name, function)

    def dpi(self):
        need(self.SetThreadDpiAwarenessContext(-4), "Cannot use physical per-monitor DPI coordinates")

    def handles(self, parent=None):
        result = []

        @self.enum_callback
        def found(handle, unused):
            result.append(handle)
            return True

        if parent is None:
            need(self.EnumWindows(found, 0), "Could not enumerate top-level windows")
        else:
            self.EnumChildWindows(parent, found, 0)
        return result

    def title(self, handle):
        size = self.GetWindowTextLengthW(handle)
        if not 0 < size < 4096:
            return ""
        text = ct.create_unicode_buffer(size + 2)
        self.GetWindowTextW(handle, text, len(text))
        return text.value

    def class_name(self, handle):
        text = ct.create_unicode_buffer(256)
        self.GetClassNameW(handle, text, len(text))
        return text.value

    def pid(self, handle):
        pid = wt.DWORD()
        need(self.GetWindowThreadProcessId(handle, ct.byref(pid)) and pid.value, "Target window process is unavailable")
        return pid.value

    def vmware_process(self, handle):
        process = self.OpenProcess(0x1000, False, self.pid(handle))
        need(process, "Cannot verify the target process image")
        try:
            path = ct.create_unicode_buffer(32768)
            size = wt.DWORD(len(path))
            need(self.QueryFullProcessImageNameW(process, 0, path, ct.byref(size)), "Cannot read the target process image")
            return Path(path.value).name.lower() in ("vmware.exe", "vmplayer.exe")
        finally:
            self.CloseHandle(process)

    @staticmethod
    def coords(rect):
        return rect.left, rect.top, rect.right, rect.bottom

    def extended_rect(self, handle):
        rect = wt.RECT()
        need(self.DwmGetWindowAttribute(handle, 9, ct.byref(rect), ct.sizeof(rect)) == 0, "Cannot read DWM window bounds")
        return self.coords(rect)

    def window_rect(self, handle):
        rect = wt.RECT()
        need(self.GetWindowRect(handle, ct.byref(rect)), "Cannot read Win32 window bounds")
        return self.coords(rect)

    def client_rect(self, handle):
        rect = wt.RECT()
        need(self.GetClientRect(handle, ct.byref(rect)), "Cannot read VMware console client rect")
        start, end = wt.POINT(rect.left, rect.top), wt.POINT(rect.right, rect.bottom)
        need(self.ClientToScreen(handle, ct.byref(start)) and self.ClientToScreen(handle, ct.byref(end)),
             "Cannot map VMware console to physical pixels")
        return start.x, start.y, end.x, end.y

    def cloaked(self, handle):
        cloaked = wt.DWORD()
        need(self.DwmGetWindowAttribute(handle, 14, ct.byref(cloaked), ct.sizeof(cloaked)) == 0, "Cannot verify window visibility")
        return bool(cloaked.value)

    def on_monitor(self, bounds):
        rect = wt.RECT(*bounds)
        monitor = self.MonitorFromRect(ct.byref(rect), 0)
        info = MONITORINFO(cbSize=ct.sizeof(MONITORINFO))
        return bool(monitor and self.GetMonitorInfoW(monitor, ct.byref(info)) and contains(self.coords(info.rcMonitor), bounds))

    def above(self, handle, *, attest_bounds=None):
        seen = {handle}
        while current := self.GetWindow(handle, 3):
            need(current not in seen and len(seen) < 4096, "Window z-order changed while checking occlusion")
            seen.add(current)
            if self.IsWindowVisible(current) and not self.IsIconic(current) and not self.cloaked(current):
                rect = self.window_rect(current)
                if attest_bounds is not None and intersects(rect, attest_bounds):
                    affinity = wt.DWORD()
                    if self.GetWindowDisplayAffinity(current, ct.byref(affinity)) and attestable_overlap(
                            affinity.value, self.GetWindowLongW(current, -20) & WS_EX_LAYERED):
                        handle = current
                        continue
                yield rect
            handle = current


class Target:
    def __init__(self, windows, title, refocus):
        self.windows = windows
        windows.dpi()
        self.handle = exact_window(((handle, windows.title(handle)) for handle in windows.handles()), title, windows.vmware_process)
        self.title = title
        self.pid = windows.pid(self.handle)
        if refocus:
            if windows.IsIconic(self.handle):
                windows.ShowWindow(self.handle, 9)
            windows.SetForegroundWindow(self.handle)
            need(windows.GetForegroundWindow() == self.handle, "Windows refused to refocus the exact VMware window; focus it manually")
        self.geometry = self.snapshot()

    def snapshot(self):
        win, handle = self.windows, self.handle
        need(win.GetAncestor(handle, 2) == handle and win.title(handle) == self.title and win.pid(handle) == self.pid,
             "VMware window identity or title changed")
        need(win.IsWindowVisible(handle) and not win.IsIconic(handle) and not win.cloaked(handle),
             "The verified VMware window is minimized, hidden, or cloaked")
        children = [child for child in win.handles(handle) if win.class_name(child) == "MKSEmbedded"
                    and win.IsWindowVisible(child) and win.class_name(win.GetParent(child)) == "VMware.GuestWindow"]
        need(len(children) == 1, "Expected precisely one visible MKSEmbedded child of VMware.GuestWindow; select the exact VM console tab")
        child = children[0]
        extended, outer, console = win.extended_rect(handle), win.window_rect(handle), win.client_rect(child)
        need(contains(extended, console) and contains(outer, console), "VMware console area is outside its verified top-level window")
        width, height = dimensions(console)
        need(width * height <= MAX_PIXELS, "VMware console client exceeds the capture size limit")
        return extended, outer, console, (child, win.GetParent(child), win.pid(child))

    def check(self, *, screen=False, attest=False):
        extended, outer, console, identity = self.snapshot()
        need(identity == self.geometry[3], "VMware console selection or child window changed during capture")
        if screen:
            win = self.windows
            above = win.above(self.handle, attest_bounds=outer) if attest else win.above(self.handle)
            guard_screen(outer, above, win.GetForegroundWindow() == self.handle, win.on_monitor(extended))
        return (extended, outer), console


class WgcSource:
    def __init__(self, target, capture_class):
        self.target = target
        self.pending = queue.Queue(maxsize=3)
        self.finished = threading.Event()
        self.stopping = threading.Event()
        self.error = None
        self.capture = capture_class(window_hwnd=target.handle, cursor_capture=None, draw_border=None,
                                     minimum_update_interval=None)

        @self.capture.event
        def on_frame_arrived(frame, control):
            if self.stopping.is_set():
                control.stop()
                return
            try:
                if not getattr(self, "dpi_set", False):
                    target.windows.dpi()
                    self.dpi_set = True
                bounds, console = target.check()
                need(frame.width * frame.height <= MAX_PIXELS, "WGC window exceeds the capture size limit")
                left, top, right, bottom = window_crop((frame.width, frame.height), bounds, console)
                pixels = frame.frame_buffer[top:bottom, left:right, :3].tobytes()
                upper = time.perf_counter_ns()
                if target.check() != (bounds, console):
                    return
                self.pending.put_nowait((self.start_ns, upper, (right - left, bottom - top), "BGR", pixels))
            except Exception as error:
                self.error = error
                control.stop()
                self.finished.set()

        @self.capture.event
        def on_closed():
            if not self.stopping.is_set():
                self.finished.set()

    def __enter__(self):
        self.start_ns = time.perf_counter_ns()
        self.control = self.capture.start_free_threaded()
        return self

    def __exit__(self, error_type, error, traceback):
        already_finished = self.control.is_finished()
        self.stopping.set()
        try:
            if not already_finished:
                self.control.stop()
        except Exception:
            if error is None:
                raise
        if error is None:
            need(not already_finished and not self.finished.is_set(), "WGC capture closed unexpectedly")
            self.check()

    def check(self):
        if self.error is not None:
            message = "Recorder could not keep up with the WGC producer" if isinstance(self.error, queue.Full) else str(self.error)
            raise CaptureError(message) from self.error
        if not self.stopping.is_set():
            need(not self.finished.is_set() and not self.control.is_finished(), "WGC capture closed unexpectedly")

    def sample(self, wait_seconds):
        self.check()
        self.target.check()
        try:
            return self.pending.get(timeout=wait_seconds)
        except queue.Empty:
            self.check()
            return None


class DIBHeader(ct.Structure):
    _fields_ = [("size", wt.DWORD), ("width", wt.LONG), ("height", wt.LONG), ("planes", wt.WORD),
                ("bits", wt.WORD), ("compression", wt.DWORD), ("image_size", wt.DWORD), ("xppm", wt.LONG),
                ("yppm", wt.LONG), ("colors", wt.DWORD), ("important", wt.DWORD)]


class WindowRender:
    def __init__(self, target, image_class):
        self.target, self.image_class = target, image_class
        self.dc = self.bitmap = self.original = None
        self.size = None
        user = ct.WinDLL("user32", use_last_error=True)
        gdi = ct.WinDLL("gdi32", use_last_error=True)
        for library, bindings in (
            (user, {"PrintWindow": (wt.BOOL, wt.HWND, wt.HDC, wt.UINT)}),
            (gdi, {"CreateCompatibleDC": (wt.HDC, wt.HDC), "DeleteDC": (wt.BOOL, wt.HDC),
                   "CreateDIBSection": (wt.HBITMAP, wt.HDC, ct.POINTER(DIBHeader), wt.UINT, ct.POINTER(ct.c_void_p), wt.HANDLE, wt.DWORD),
                   "SelectObject": (wt.HANDLE, wt.HDC, wt.HANDLE), "DeleteObject": (wt.BOOL, wt.HANDLE),
                   "GdiFlush": (wt.BOOL,)}),
        ):
            for name, (result, *args) in bindings.items():
                function = getattr(library, name)
                function.restype, function.argtypes = result, args
                setattr(self, name, function)

    def __enter__(self):
        self.dc = self.CreateCompatibleDC(None)
        need(self.dc, "Cannot create an offscreen DC for VMware attestation")
        return self

    def release_bitmap(self):
        if self.bitmap:
            if self.original:
                self.SelectObject(self.dc, self.original)
            self.DeleteObject(self.bitmap)
            self.bitmap = self.original = None

    def __exit__(self, *error):
        self.release_bitmap()
        self.DeleteDC(self.dc)

    def __call__(self, bounds, console):
        _, outer = bounds
        width, height = size = dimensions(outer)
        need(0 < width * height <= MAX_PIXELS, "Attestation window exceeds the capture size limit")
        if size != self.size:
            self.release_bitmap()
            self.bits = ct.c_void_p()
            self.stride = width * 4
            self.length = self.stride * height
            header = DIBHeader(size=ct.sizeof(DIBHeader), width=width, height=-height, planes=1, bits=32)
            self.bitmap = self.CreateDIBSection(self.dc, ct.byref(header), 0, ct.byref(self.bits), None, 0)
            need(self.bitmap and self.bits.value, "Cannot allocate the offscreen VMware bitmap")
            self.original = self.SelectObject(self.dc, self.bitmap)
            need(self.original, "Cannot select the offscreen VMware bitmap")
            self.size = size
        ct.memset(self.bits, 0xA5, self.length)
        if not self.PrintWindow(self.target.handle, self.dc, 2) or not self.GdiFlush():
            return None
        left, top, right, bottom = window_crop(size, (outer,), console)
        base = self.bits.value + top * self.stride + left * 4
        raw = b"".join(ct.string_at(base + row * self.stride, (right - left) * 4) for row in range(bottom - top))
        pixels = self.image_class.frombytes("RGB", dimensions(console), raw, "raw", "BGRX").tobytes()
        if b"\xA5\xA5\xA5\xA5" in raw:
            return None
        return pixels


class ScreenSource:
    def __init__(self, target, fps, grabber, *, render=None, initial=None):
        self.target = target
        self.period_ns = SECOND // fps
        self.grabber = grabber
        self.render = render
        self.initial = initial
        self.next_ns = 0

    def check(self):
        if self.render is not None:
            return self.target.check(screen=True, attest=True)
        return self.target.check(screen=True)

    def __enter__(self):
        self.check()
        return self

    def __exit__(self, error_type, error, traceback):
        pass

    def sample(self, wait_seconds):
        remaining = self.next_ns - time.perf_counter_ns()
        if remaining > 0:
            time.sleep(min(wait_seconds, remaining / SECOND))
            if time.perf_counter_ns() < self.next_ns:
                return None
        bounds, console = self.check()
        reference = self.render(bounds, console) if self.render is not None else None
        if self.render is not None and reference is None:
            self.next_ns = time.perf_counter_ns() + self.period_ns
            return None
        lower = time.perf_counter_ns()
        image = self.grabber.grab(console)
        upper = time.perf_counter_ns()
        self.next_ns = max(lower + self.period_ns, upper)
        if self.check() != (bounds, console):
            return None
        size = dimensions(console)
        need(image.size == size, "Screen grab size changed")
        pixels = image.rgb
        if self.render is not None and pixels != reference:
            return None
        if self.initial is not None:
            if (size, pixels) != self.initial:
                return None
            self.initial = None
        return lower, upper, size, "RGB", pixels


def encode_png(image_class, size, color, pixels):
    need(len(pixels) == size[0] * size[1] * 3, "Console frame pixel buffer has the wrong length")
    image = image_class.frombytes("RGB", size, pixels, "raw", color)
    with io.BytesIO() as output:
        image.save(output, format="PNG", compress_level=1)
        return output.getvalue()


def record(args, archive, image_class, source, target, state):
    duration = int(args.duration * SECOND)
    preroll = int(args.preroll * SECOND)

    def click_once():
        state["click"] = run_pointer(args.click_argv, args.click_timeout)

    with ThreadPoolExecutor(max_workers=1) as executor, source:
        deadline = time.perf_counter_ns() + 3 * SECOND
        start = None
        pointer = None
        while True:
            now = time.perf_counter_ns()
            if pointer is not None and pointer.done():
                pointer.result()
                pointer = None
            if now >= deadline:
                need(start is not None, "No verified frame before the startup deadline; check occlusion or PrintWindow pixel agreement")
                if not archive.diagnostic:
                    need(now - archive.frames[-1]["upperNs"] <= archive.max_gap_ns, "Capture ended with no recent verified frame")
                need(not args.click_argv or state["click"] is not None, "Capture ended without a verified pointer bracket")
                source.check() if isinstance(source, ScreenSource) else target.check()
                break
            if start is not None:
                if not archive.diagnostic:
                    need(now - archive.frames[-1]["upperNs"] <= archive.max_gap_ns, "No recent verified frame; capture continuity lost")
                if args.click_argv and pointer is None and state["click"] is None and now - start >= preroll:
                    source.check() if isinstance(source, ScreenSource) else target.check()
                    pointer = executor.submit(click_once)
            sample = source.sample(min(0.02, (deadline - now) / SECOND))
            if sample is None:
                continue
            lower, upper, size, color, pixels = sample
            need(len(pixels) == size[0] * size[1] * 3, "Console frame pixel buffer has the wrong length")
            archive.append(lower, upper, pixels, lambda: encode_png(image_class, size, color, pixels), size)
            if start is None:
                start = upper
                deadline = start + duration


def parse_args(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--output", required=True, type=Path, help="new per-attempt directory; parent must exist")
    parser.add_argument("--run-id", required=True)
    parser.add_argument("--attempt-id", required=True, help="isolated pointer label prefix; click label is <attempt-id>-start")
    parser.add_argument("--mode", required=True, choices=("keep", "restore"))
    parser.add_argument("--vm-title", required=True, help="exact full top-level window title, not a substring")
    parser.add_argument("--backend", choices=("auto", "wgc", "screen"), default="screen",
                        help="screen (default; auto is an alias) for timed attempts, wgc for no-click diagnostics")
    parser.add_argument("--refocus", action="store_true", help="request foreground for this exact HWND before recording")
    parser.add_argument("--attest-overlays", metavar="WGC_PNG", type=Path,
                        help="for screen: reviewed initial WGC PNG plus exact MSS/PrintWindow agreement on every frame")
    parser.add_argument("--fps", type=int, default=60, help="screen fallback polling rate (WGC uses the native update rate)")
    parser.add_argument("--duration", type=float, default=12, help="seconds after first verified frame (1–45)")
    parser.add_argument("--preroll", type=float, default=0.05, help="seconds of capture before launching the pointer")
    parser.add_argument("--click-timeout", type=float, default=1.8, help="seconds to wait for the pointer acknowledgment (at most 2)")
    parser.add_argument("--max-gap-ms", type=int, default=250, help="maximum frame-to-frame time budget (20–500 ms)")
    parser.add_argument("--max-mib", type=int, default=512, help="PNG disk budget in MiB (1–4096)")
    parser.add_argument("--click-argv", nargs=argparse.REMAINDER, help="last option; verified isolated X11 pointer executable and arguments")
    args = parser.parse_args(argv)
    if args.backend == "auto":
        args.backend = "screen"
    if args.attest_overlays and args.backend != "screen":
        parser.error("--attest-overlays requires the screen backend")
    if not all(re.fullmatch(r"[A-Za-z0-9._-]{1,80}", value) for value in (args.run_id, args.attempt_id)) or not 1 <= len(args.vm_title) <= 1024 or not args.vm_title.strip():
        parser.error("invalid run ID, attempt ID or exact window title")
    if not re.fullmatch(rf"{args.mode}(?:-[a-z0-9]+)*", args.attempt_id) or len(args.attempt_id) > 44 or args.attempt_id.endswith(("-start", "-ready")):
        parser.error("attempt ID must start with the mode and omit the -start/-ready suffix")
    if (not 1 <= args.duration <= 45 or not 0.05 <= args.preroll <= 5 or not 0.05 <= args.click_timeout <= 2
            or not 1 <= args.fps <= 120 or not 20 <= args.max_gap_ms <= 500 or not 1 <= args.max_mib <= 4096):
        parser.error("capture settings must be within the documented bounds")
    if args.click_argv is not None:
        if args.backend == "wgc":
            parser.error("WGC is diagnostic only; use --backend screen --refocus for a timed click")
        if (not args.click_argv or not Path(args.click_argv[0]).is_absolute() or Path(args.click_argv[0]).suffix.lower() != ".exe"
                or not Path(args.click_argv[0]).is_file()):
            parser.error("--click-argv requires the absolute path to an existing .exe, followed by the verified pointer arguments")
        if args.duration < args.preroll + args.click_timeout + 0.25:
            parser.error("duration must leave capture time after preroll and the click timeout")
    return args


def main(argv=None):
    args = parse_args(argv)
    archive = None
    state = {"click": None}
    try:
        archive = Archive(args.output, args.run_id, args.attempt_id, args.mode, args.vm_title,
                          max_bytes=args.max_mib << 20, max_gap_ns=args.max_gap_ms * MS, diagnostic=args.backend == "wgc")
        target = Target(Win32(), args.vm_title, args.refocus)
        from PIL import Image

        if args.backend == "wgc":
            try:
                from windows_capture import WindowsCapture
            except ImportError as error:
                raise CaptureError("WGC requires windows-capture 2.0.1 with numpy and cv2") from error
            print("Recording a no-click diagnostic of the verified VMware console via WGC", file=sys.stderr, flush=True)
            source = WgcSource(target, WindowsCapture)
            record(args, archive, Image, source, target, state)
        else:
            from mss import MSS

            print("Recording the verified VMware console via foreground-guarded MSS", file=sys.stderr, flush=True)
            with MSS() as grabber:
                if args.attest_overlays:
                    reference = args.attest_overlays
                    need(reference.is_file() and 0 < reference.stat().st_size <= MAX_FRAME_BYTES, "Invalid initial WGC PNG file")
                    with Image.open(reference, formats=("PNG",)) as image:
                        need(image.width * image.height <= MAX_PIXELS, "Initial WGC PNG exceeds the capture size limit")
                        initial = image.size, image.convert("RGB").tobytes()
                    channels = [initial[1][offset::3] for offset in range(3)]
                    need(any(min(channel) != max(channel) for channel in channels), "Initial WGC PNG must show the reviewed menu, not a flat frame")
                    del channels
                    with WindowRender(target, Image) as render:
                        source = ScreenSource(target, args.fps, grabber, render=render, initial=initial)
                        record(args, archive, Image, source, target, state)
                else:
                    record(args, archive, Image, ScreenSource(target, args.fps, grabber), target, state)
        archive.finish(state["click"], complete=bool(args.click_argv))
    except (Exception, KeyboardInterrupt) as error:
        if archive is not None:
            try:
                archive.finish(state["click"], complete=False)
            except (OSError, ValueError) as archive_error:
                print(f"Could not archive partial capture: {archive_error}", file=sys.stderr)
        print(f"CAPTURE NOT ACCEPTED: {error or type(error).__name__}", file=sys.stderr)
        return 1
    print(args.output / "capture.json")
    return 0


if __name__ == "__main__":
    sys.exit(main())
