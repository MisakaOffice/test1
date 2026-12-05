"""Capture only the verified disposable VMware guest viewport using local WGC."""

import argparse
import ctypes as ct
import os
import re
import sys
import threading
import time
from ctypes import wintypes as wt

from landist_rc_migrate import CHILD, PHOTOS, ROOT
from landist_windows_smoke import inventory, require


LIBS = r"E:\CloudOS-Logo-QA-20261204\capture-libs"


def capture(nonce, suffix=""):
    require(re.fullmatch(r"[a-f0-9]{24}", nonce), "Invalid attempt")
    require(not suffix or re.fullmatch(r"-[a-z0-9]{1,12}", suffix), "Invalid evidence suffix")
    fresh = ROOT / ("r1-wgc-" + nonce)
    vmx = (fresh if fresh.exists() else CHILD) / "rc1.vmx"
    require(vmx.resolve() == vmx and os.path.normcase(vmx) in inventory(), "Disposable VM is not running")
    expected_name = f"CloudOS LAN QA Draft {nonce}"
    expected_serial = f"serial-migration-installed-{nonce}.log"
    settings = vmx.read_text(encoding="utf-8")
    for line in (f'displayName = "{expected_name}"', f'serial0.fileName = "{expected_serial}"',
                 'sata0:0.fileName = "rc1-child.vmdk"', 'ethernet0.present = "FALSE"'):
        require(line in settings.splitlines(), "Unexpected disposable VMX binding")
    vmware_log = (vmx.parent / "vmware.log").read_text(encoding="utf-8", errors="replace")
    require(str(vmx).lower() in vmware_log.lower() and expected_name in vmware_log, "Active VMware process did not log this VMX")
    sys.path.insert(0, LIBS)
    import cv2
    from windows_capture import WindowsCapture

    user = ct.WinDLL("user32", use_last_error=True)
    user.SetProcessDPIAware()
    user.FindWindowW.argtypes = (wt.LPCWSTR, wt.LPCWSTR)
    user.FindWindowW.restype = wt.HWND
    user.GetWindowTextW.argtypes = (wt.HWND, wt.LPWSTR, ct.c_int)
    user.GetWindowRect.argtypes = (wt.HWND, ct.POINTER(wt.RECT))
    user.GetClassNameW.argtypes = (wt.HWND, wt.LPWSTR, ct.c_int)
    user.IsWindowVisible.argtypes = (wt.HWND,)
    callback_type = ct.WINFUNCTYPE(wt.BOOL, wt.HWND, wt.LPARAM)
    user.EnumChildWindows.argtypes = (wt.HWND, callback_type, wt.LPARAM)
    title = expected_name + " - VMware Workstation"
    deadline = time.monotonic() + 8
    top = user.FindWindowW(None, title)
    while not top and time.monotonic() < deadline:
        time.sleep(0.2)
        top = user.FindWindowW(None, title)
    require(top, "No VMware window with this attempt's unique title")

    target = PHOTOS / f"landist-rc-windows-screen-{nonce}{suffix}.png"
    require(not target.exists(), "Refusing to overwrite an earlier capture")
    event = threading.Event()
    errors = []
    app = WindowsCapture(window_hwnd=top, cursor_capture=None, draw_border=None, minimum_update_interval=None)

    @app.event
    def on_frame_arrived(frame, control):
        try:
            name = ct.create_unicode_buffer(380)
            user.GetWindowTextW(top, name, len(name))
            require(name.value == title, "VMware tab changed; refusing capture")
            guests = []

            @callback_type
            def select(handle, unused):
                user.GetClassNameW(handle, name, len(name))
                if name.value == "MKSEmbedded" and user.IsWindowVisible(handle):
                    guests.append(handle)
                return True

            user.EnumChildWindows(top, select, 0)
            if len(guests) != 1:
                return
            outer, guest = wt.RECT(), wt.RECT()
            if not (user.GetWindowRect(top, ct.byref(outer)) and user.GetWindowRect(guests[0], ct.byref(guest))):
                return
            left, right = guest.left - outer.left, guest.right - outer.left
            up, down = guest.top - outer.top, guest.bottom - outer.top
            if not (outer.right - outer.left == frame.width and outer.bottom - outer.top == frame.height
                    and 0 <= left < right <= frame.width and 0 <= up < down <= frame.height):
                return
            user.GetWindowTextW(top, name, len(name))
            require(name.value == title, "VMware tab changed before viewport write")
            image = frame.frame_buffer[up:down, left:right, :3]
            encoded, payload = cv2.imencode(".png", image)
            require(encoded and len(payload) <= 8 << 20, "Viewport encode or evidence size failed")
            with target.open("xb") as output:
                output.write(payload.tobytes())
        except Exception as error:
            errors.append(str(error))
        control.stop()
        event.set()

    @app.event
    def on_closed():
        event.set()

    session = app.start_free_threaded()
    try:
        event.wait(10)
    finally:
        if not session.is_finished():
            session.stop()
    require(target.is_file() and not errors, f"No verified VMware guest viewport: {errors}")
    return target


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("attempt")
    parser.add_argument("--suffix", default="")
    args = parser.parse_args()
    try:
        print(capture(args.attempt, args.suffix))
    except (ValueError, OSError, RuntimeError) as error:
        parser.exit(1, f"{error}\n")
