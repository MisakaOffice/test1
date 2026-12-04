"""Opt-in Windows LTSC QA probe: live observations to stdout and COM1; never writes disks itself."""

import argparse
import ctypes
import datetime as dt
import hashlib
import json
import os
import re
import stat
import sys
from ctypes import wintypes
from pathlib import Path


MAX_BYTES = 4096
MAX_AGE = dt.timedelta(minutes=10)
IDENTIFIER = re.compile(r"[A-Za-z0-9][A-Za-z0-9_-]{0,79}")
MARKER = Path(r"C:\CloudOS-gui-1820-marker.txt")
FIXTURE = Path(r"C:\CloudOS-gui-1820-baseline.txt")


def need(condition, message):
    if not condition:
        raise ValueError(message)


def instant(value):
    match = re.fullmatch(r"([0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2})(?:\.([0-9]{1,9}))?Z", value) if isinstance(value, str) else None
    need(match is not None, "Expected a UTC timestamp ending in Z")
    micros = (match[2] or "").ljust(6, "0")[:6]
    return dt.datetime.fromisoformat(f"{match[1]}.{micros}+00:00")


def utc_text(value):
    return value.isoformat(timespec="microseconds").replace("+00:00", "Z")


def parse_control(payload):
    def unique(pairs):
        result = {}
        for key, value in pairs:
            need(key not in result, "Duplicate attempt control field")
            result[key] = value
        return result

    need(0 < len(payload) <= MAX_BYTES, "Attempt control must be 1–4096 bytes")
    data = json.loads(payload.decode("utf-8"), object_pairs_hook=unique)
    need(isinstance(data, dict) and set(data) == {"schemaVersion", "runId", "attemptId", "mode", "issuedAtUtc"}
         and type(data["schemaVersion"]) is int and data["schemaVersion"] == 1, "Invalid attempt control schema")
    need(all(isinstance(data[key], str) and IDENTIFIER.fullmatch(data[key]) for key in ("runId", "attemptId"))
         and data["mode"] in ("keep", "restore") and data["attemptId"].startswith(data["mode"] + "-")
         and len(data["attemptId"]) > len(data["mode"]) + 1, "Invalid run, mode or attempt ID")
    instant(data["issuedAtUtc"])
    return data


def build_evidence(control, live, boot_utc, now_utc):
    observed = instant(live["explorer"]["observedAtUtc"])
    issued, boot, now = (instant(value) for value in (control["issuedAtUtc"], boot_utc, now_utc))
    need(issued < boot <= observed <= now <= issued + MAX_AGE, "Attempt control is stale or was not issued before this Windows boot")
    windows = live["windows"]
    need(live["boot"] == {"nativeVhd": True, "systemDrive": "C:\\"} and live["boot"]["nativeVhd"] is True
         and (windows["editionId"], windows["displayVersion"], windows["build"]) == ("EnterpriseS", "21H2", "19044"),
         "Expected Windows 10 LTSC 2021 native VHD boot")
    need(type(windows["ubr"]) is int and windows["ubr"] >= 0
         and re.fullmatch(r"[A-Za-z0-9-]+", windows["uiLanguage"]) and re.fullmatch(r"[A-Za-z0-9_-]+", windows["machineName"]),
         "Invalid Windows revision, locale or computer name")
    explorer, fixture, marker = (live[key] for key in ("explorer", "fixture", "marker"))
    need(all(type(explorer[key]) is int and explorer[key] > 0 for key in ("pid", "sessionId", "consoleSessionId"))
         and explorer["sessionId"] == explorer["consoleSessionId"] and explorer["path"].casefold() == r"c:\windows\explorer.exe"
         and explorer["desktop"] == "Default" and explorer["windowStation"] == "WinSta0"
         and re.fullmatch(r"[A-Fa-f0-9]+", explorer["taskbarWindow"]) and int(explorer["taskbarWindow"], 16) > 0,
         "No interactive console Explorer/taskbar")
    need(fixture["exists"] is True and isinstance(fixture["contents"], str) and fixture["contents"], "Missing baseline control file")
    run, attempt, mode = (control[key] for key in ("runId", "attemptId", "mode"))
    keep = mode == "keep"
    need(marker["exists"] is keep and marker["contents"] == (f"{run}/{attempt}" if keep else None), "Marker does not match this attempt and mode")
    receipt = {**live, "schemaVersion": 2, "runId": run, "attemptId": attempt, "phase": mode, "ok": True,
               "timestampUtc": now_utc, "bootObservedAtUtc": boot_utc, "controlIssuedAtUtc": control["issuedAtUtc"]}
    data = (json.dumps(receipt, ensure_ascii=True, separators=(",", ":")) + "\n").encode("ascii")
    digest = hashlib.sha256(data).hexdigest()
    serial = (f"{run} attemptId={attempt} phase={mode} result=PASS windows=EnterpriseS 21H2 build=19044.{windows['ubr']} "
              f"ui={windows['uiLanguage']} computer={windows['machineName']} explorerPid={explorer['pid']} "
              f"session={explorer['sessionId']} marker={'present' if keep else 'absent'} nativeVhd=true guestSha256={digest}\r\n")
    return data, serial.encode("ascii")


def bind(library, name, result, *arguments):
    function = getattr(library, name)
    function.restype, function.argtypes = result, arguments
    return function


def kernel():
    return ctypes.WinDLL("kernel32", use_last_error=True)


def open_regular_readonly(path):
    if sys.platform != "win32":
        return os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    import msvcrt

    lib = kernel()
    create = bind(lib, "CreateFileW", wintypes.HANDLE, wintypes.LPCWSTR, wintypes.DWORD, wintypes.DWORD,
                  wintypes.LPVOID, wintypes.DWORD, wintypes.DWORD, wintypes.HANDLE)
    attributes = bind(lib, "GetFileInformationByHandleEx", wintypes.BOOL, wintypes.HANDLE, ctypes.c_int, wintypes.LPVOID, wintypes.DWORD)
    close = bind(lib, "CloseHandle", wintypes.BOOL, wintypes.HANDLE)
    file = create(str(path), 0x80000000, 1, None, 3, 0x00200000, None)
    if file == ctypes.c_void_p(-1).value:
        raise ctypes.WinError(ctypes.get_last_error())
    try:
        info = (wintypes.DWORD * 2)()
        if not attributes(file, 9, ctypes.byref(info), ctypes.sizeof(info)):
            raise ctypes.WinError(ctypes.get_last_error())
        need(not info[0] & (stat.FILE_ATTRIBUTE_REPARSE_POINT | stat.FILE_ATTRIBUTE_DIRECTORY | stat.FILE_ATTRIBUTE_DEVICE),
             "QA control file is a directory, device or reparse point")
        descriptor = msvcrt.open_osfhandle(file, os.O_RDONLY | os.O_BINARY)
    except (OSError, ValueError):
        close(file)
        raise
    return descriptor


def read_observation(path):
    info = None
    try:
        info = path.lstat()
        need(stat.S_ISREG(info.st_mode) and info.st_nlink == 1 and info.st_size <= MAX_BYTES
             and not getattr(info, "st_file_attributes", 0) & stat.FILE_ATTRIBUTE_REPARSE_POINT, "Invalid QA marker or control file")
        with os.fdopen(open_regular_readonly(path), "rb") as stream:
            opened = os.fstat(stream.fileno())
            need(stat.S_ISREG(opened.st_mode) and os.path.samestat(info, opened) and opened.st_nlink == 1, "QA file changed while opening")
            data = stream.read(MAX_BYTES + 1)
            after = os.fstat(stream.fileno())
            need(after.st_mtime_ns == opened.st_mtime_ns and len(data) == after.st_size <= MAX_BYTES, "QA file changed while reading")
        return {"path": str(path), "exists": True, "contents": data.decode("utf-8")}
    except FileNotFoundError:
        need(info is None, "QA file disappeared while reading")
        return {"path": str(path), "exists": False, "contents": None}


def live_explorer(lib):
    user = ctypes.WinDLL("user32", use_last_error=True)
    dword_ptr = ctypes.POINTER(wintypes.DWORD)
    get_console = bind(lib, "WTSGetActiveConsoleSessionId", wintypes.DWORD)
    process_session = bind(lib, "ProcessIdToSessionId", wintypes.BOOL, wintypes.DWORD, dword_ptr)
    open_process = bind(lib, "OpenProcess", wintypes.HANDLE, wintypes.DWORD, wintypes.BOOL, wintypes.DWORD)
    image_name = bind(lib, "QueryFullProcessImageNameW", wintypes.BOOL, wintypes.HANDLE, wintypes.DWORD, wintypes.LPWSTR, dword_ptr)
    close = bind(lib, "CloseHandle", wintypes.BOOL, wintypes.HANDLE)
    station = bind(user, "GetProcessWindowStation", wintypes.HANDLE)
    object_info = bind(user, "GetUserObjectInformationW", wintypes.BOOL, wintypes.HANDLE, ctypes.c_int, wintypes.LPVOID, wintypes.DWORD, dword_ptr)
    input_desktop = bind(user, "OpenInputDesktop", wintypes.HANDLE, wintypes.DWORD, wintypes.BOOL, wintypes.DWORD)
    close_desktop = bind(user, "CloseDesktop", wintypes.BOOL, wintypes.HANDLE)
    thread_desktop = bind(user, "GetThreadDesktop", wintypes.HANDLE, wintypes.DWORD)
    current_thread = bind(lib, "GetCurrentThreadId", wintypes.DWORD)
    shell_window = bind(user, "GetShellWindow", wintypes.HWND)
    find_window = bind(user, "FindWindowW", wintypes.HWND, wintypes.LPCWSTR, wintypes.LPCWSTR)
    visible = bind(user, "IsWindowVisible", wintypes.BOOL, wintypes.HWND)
    window_owner = bind(user, "GetWindowThreadProcessId", wintypes.DWORD, wintypes.HWND, dword_ptr)
    metrics = bind(user, "GetSystemMetrics", ctypes.c_int, ctypes.c_int)

    def session(pid):
        result = wintypes.DWORD()
        need(process_session(pid, ctypes.byref(result)), "Process does not have a Windows session")
        return result.value

    def name(handle):
        value, needed = ctypes.create_unicode_buffer(128), wintypes.DWORD()
        need(handle and object_info(handle, 2, value, ctypes.sizeof(value), ctypes.byref(needed)), "Cannot identify interactive desktop")
        return value.value

    console = get_console()
    need(0 < console < 0xffffffff and session(os.getpid()) == console and not metrics(0x1000), "Run QA from the local Windows console, not a service or RDP")
    desk = input_desktop(0, False, 0x0001)
    need(desk, "Cannot open the active input desktop")
    try:
        station_name, desktop_name = name(station()), name(desk)
        need(desktop_name == name(thread_desktop(current_thread())) == "Default", "The console is not unlocked on the Default desktop")
    finally:
        close_desktop(desk)
    shell, taskbar = shell_window(), find_window("Shell_TrayWnd", None)
    owner, taskbar_owner = wintypes.DWORD(), wintypes.DWORD()
    need(shell and taskbar and visible(taskbar) and window_owner(shell, ctypes.byref(owner))
         and window_owner(taskbar, ctypes.byref(taskbar_owner)) and owner.value == taskbar_owner.value and session(owner.value) == console,
         "Active Explorer shell and taskbar do not belong to the console")
    process = open_process(0x1000, False, owner.value)
    need(process, "Cannot query the Explorer process")
    try:
        pathname, length = ctypes.create_unicode_buffer(1024), wintypes.DWORD(1024)
        need(image_name(process, 0, pathname, ctypes.byref(length)), "Cannot identify the Explorer executable")
    finally:
        close(process)
    return {"pid": owner.value, "sessionId": console, "consoleSessionId": console, "path": pathname.value,
            "desktop": desktop_name, "windowStation": station_name, "taskbarWindow": f"{taskbar:x}",
            "observedAtUtc": utc_text(dt.datetime.now(dt.timezone.utc))}


def observe_windows():
    import winreg

    lib = kernel()
    is_native = bind(lib, "IsNativeVhdBoot", wintypes.BOOL, ctypes.POINTER(wintypes.BOOL))
    windows_dir = bind(lib, "GetWindowsDirectoryW", wintypes.UINT, wintypes.LPWSTR, wintypes.UINT)
    computer_name = bind(lib, "GetComputerNameW", wintypes.BOOL, wintypes.LPWSTR, ctypes.POINTER(wintypes.DWORD))
    ui_language = bind(lib, "GetUserDefaultUILanguage", wintypes.WORD)
    locale_name = bind(lib, "LCIDToLocaleName", ctypes.c_int, wintypes.DWORD, wintypes.LPWSTR, ctypes.c_int, wintypes.DWORD)
    uptime = bind(lib, "GetTickCount64", ctypes.c_ulonglong)
    native, name, length, locale, directory = (wintypes.BOOL(), ctypes.create_unicode_buffer(256), wintypes.DWORD(256),
                                               ctypes.create_unicode_buffer(85), ctypes.create_unicode_buffer(260))
    need(is_native(ctypes.byref(native)) and native.value and 0 < windows_dir(directory, len(directory)) < len(directory)
         and directory.value.casefold() == r"c:\windows", "Expected a native VHD boot of C:\\Windows")
    need(computer_name(name, ctypes.byref(length)) and locale_name(ui_language(), locale, len(locale), 0), "Cannot identify Windows computer or UI language")
    with winreg.OpenKey(winreg.HKEY_LOCAL_MACHINE, r"SOFTWARE\Microsoft\Windows NT\CurrentVersion", 0,
                        winreg.KEY_QUERY_VALUE | winreg.KEY_WOW64_64KEY) as key:
        values = [winreg.QueryValueEx(key, name)[0] for name in ("EditionID", "DisplayVersion", "CurrentBuildNumber", "UBR")]
    windows = dict(zip(("editionId", "displayVersion", "build", "ubr"), values), uiLanguage=locale.value, machineName=name.value)
    boot = dt.datetime.now(dt.timezone.utc) - dt.timedelta(milliseconds=uptime())
    observed = live_explorer(lib)
    marker, fixture = read_observation(MARKER), read_observation(FIXTURE)
    confirmed = live_explorer(lib)
    need(all(value == confirmed[key] for key, value in observed.items() if key != "observedAtUtc"), "Console changed while reading QA files")
    return {"boot": {"nativeVhd": True, "systemDrive": "C:\\"}, "windows": windows, "explorer": confirmed,
            "marker": marker, "fixture": fixture}, utc_text(boot)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--qa-only", action="store_true", required=True, help="opt in to writing the result to the QA COM1 port")
    parser.parse_args()
    if sys.platform != "win32":
        parser.error("requires an interactive Windows QA console")
    try:
        control = parse_control(sys.stdin.buffer.read(MAX_BYTES + 1))
        live, boot = observe_windows()
        receipt, line = build_evidence(control, live, boot, utc_text(dt.datetime.now(dt.timezone.utc)))
        try:
            import serial
        except ImportError as error:
            raise ValueError("install pyserial 3.5 in the QA Python environment") from error
        with serial.Serial("COM1", 115200, write_timeout=2) as port:
            need(sys.stdout.buffer.write(receipt) == len(receipt), "Incomplete JSON output")
            sys.stdout.buffer.flush()
            need(port.write(line) == len(line), "Incomplete COM1 result; discard this attempt")
    except (OSError, ValueError, TypeError, RecursionError) as error:
        print(f"QA probe not accepted: {error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
