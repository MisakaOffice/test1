"""Compress only four explicitly approved, offline QA host files in place."""

import ctypes
import hashlib
import json
import msvcrt
import os
import shutil
import stat
import time
from ctypes import wintypes
from pathlib import Path

from landist_rc_vmware import PHOTOS, guarded_parent
from landist_windows_loopback import backing_chain, exclusive, named_protected, require, save_json
from landist_windows_smoke import inventory


R2 = "1b0be56d547ca5339728f83b"
R3 = "d80f1ee17c3b1fbd901e03a2"
FAILED = "7709683393704bbc9f883cc1"
C_ROOT = Path("C:/CloudOS-Landist-QA")
E_ROOT = Path("E:/CloudOS-Landist-QA")
R3_DISK = C_ROOT / f"native-settle-{R3}/rc1-child.vmdk"
RECEIPT = PHOTOS / "landist-native-settle-04-host-compression.json"
DISK = "rc1-child.vmdk"
LOCK_SUFFIXES = {".lck", ".vmem", ".vmss", ".vmsn"}
REFUSE_ATTRIBUTES = 0x200 | 0x400 | 0x4000
COMPRESSED = 0x800


def native_functions():
    kernel = ctypes.WinDLL("kernel32", use_last_error=True)
    kernel.CreateFileW.argtypes = (wintypes.LPCWSTR, wintypes.DWORD, wintypes.DWORD, ctypes.c_void_p,
                                  wintypes.DWORD, wintypes.DWORD, wintypes.HANDLE)
    kernel.CreateFileW.restype = wintypes.HANDLE
    kernel.CloseHandle.argtypes = (wintypes.HANDLE,)
    kernel.DeviceIoControl.argtypes = (wintypes.HANDLE, wintypes.DWORD, ctypes.c_void_p, wintypes.DWORD,
                                      ctypes.c_void_p, wintypes.DWORD, ctypes.POINTER(wintypes.DWORD), ctypes.c_void_p)
    kernel.DeviceIoControl.restype = wintypes.BOOL
    kernel.GetCompressedFileSizeW.argtypes = (wintypes.LPCWSTR, ctypes.POINTER(wintypes.DWORD))
    kernel.GetCompressedFileSizeW.restype = wintypes.DWORD
    return kernel


def allocated(kernel, path):
    high = wintypes.DWORD()
    ctypes.set_last_error(0)
    low = kernel.GetCompressedFileSizeW(str(path), ctypes.byref(high))
    if low == 0xffffffff and ctypes.get_last_error():
        raise ctypes.WinError(ctypes.get_last_error())
    return (high.value << 32) | low


def strictly_offline(paths):
    running = set(inventory())
    require(running == set(named_protected()), "Unexpected VM in the running inventory")
    for path in paths:
        require(path.resolve() == path and path.drive in {"C:", "E:"}, f"Redirected QA path: {path}")
        base = path.parent.parent if path.parent.name == "prepublish-clean" else path.parent
        for directory in {path.parent, base}:
            require(not any(item.suffix.lower() in LOCK_SUFFIXES for item in directory.iterdir()), f"Locked/suspended QA path: {directory}")
        require(not any(Path(item).is_relative_to(Path(os.path.normcase(base))) for item in running), f"QA VM is running: {base}")


def digest_stream(stream, length):
    stream.seek(0)
    remaining = length
    digest = hashlib.sha256()
    deadline = time.monotonic() + 90
    while remaining:
        data = stream.read(min(remaining, 4 << 20))
        require(data and time.monotonic() < deadline, "Short read or hash deadline exceeded")
        digest.update(data)
        remaining -= len(data)
    require(not stream.read(1), "File grew during verification")
    return digest.hexdigest()


def compress(kernel, path, size, expected):
    from landist_reuse_readonly import reader
    from unittest.mock import patch

    prior = path.lstat()
    require(stat.S_ISREG(prior.st_mode) and prior.st_nlink == 1 and prior.st_size == size
            and not prior.st_file_attributes & (REFUSE_ATTRIBUTES | COMPRESSED), f"Unexpected host attributes: {path}")
    before = allocated(kernel, path)
    handle = kernel.CreateFileW(str(path), 0xC0000000, 0, None, 3, 0x00200000, None)
    if handle == ctypes.c_void_p(-1).value:
        raise ctypes.WinError(ctypes.get_last_error())
    try:
        descriptor = msvcrt.open_osfhandle(handle, os.O_RDWR | os.O_BINARY)
    except OSError:
        kernel.CloseHandle(handle)
        raise
    with os.fdopen(descriptor, "r+b", buffering=0) as stream:
        current = os.fstat(descriptor)
        require((current.st_ino, current.st_size) == (prior.st_ino, size), f"File identity changed: {path}")
        digest = digest_stream(stream, size)
        require(not expected or digest == expected, f"Pre-compression SHA-256 mismatch: {path}")
        print(f"Verified prior bytes: {path} {digest}", flush=True)
        compression_default = ctypes.c_ushort(1)
        returned = wintypes.DWORD()
        if not kernel.DeviceIoControl(handle, 0x0009C040, ctypes.byref(compression_default), ctypes.sizeof(compression_default),
                                      None, 0, ctypes.byref(returned), None):
            raise ctypes.WinError(ctypes.get_last_error())
        os.fsync(descriptor)
        require(digest_stream(stream, size) == digest, f"Post-compression SHA-256 mismatch: {path}")
    final = path.lstat()
    require((final.st_ino, final.st_size) == (prior.st_ino, size) and final.st_file_attributes & COMPRESSED
            and not final.st_file_attributes & REFUSE_ATTRIBUTES, f"Unexpected host state after compression: {path}")
    after = allocated(kernel, path)
    with patch.object(reader, "DISK", path), reader.protected_image(path) as readback:
        require(digest_stream(readback, size) == digest, f"Independent host-open readback mismatch: {path}")
    return dict(path=str(path), logicalBytes=size, sha256=digest, allocatedBefore=before, allocatedAfter=after,
                savedBytes=before-after, matchedExistingReceipt=bool(expected), fullPostCompressionReadback=True)


def publish_receipt(nonce):
    report = json.loads((PHOTOS / f"landist-native-settle-{nonce}-publish.json").read_bytes())
    require(report["nonce"] == nonce and report["outcome"] in ("r2-published", "r3-published") and report["protectedVMsPreserved"],
            "No verified publication receipt")
    return report


def approved_targets():
    targets = []
    for nonce in (R2, R3):
        folder = E_ROOT / f"native-settle-{nonce}/prepublish-clean"
        metadata = publish_receipt(nonce)["prepublishCheckpoint"]
        require(Path(metadata["scratch"]) == folder and metadata == json.loads((folder / "receipt.json").read_bytes()),
                "Checkpoint receipt differs from the authenticated publication evidence")
        firmware = (folder / "boot.nvram").read_bytes()
        require(len(firmware) == metadata["nvramBytes"] and hashlib.sha256(firmware).hexdigest() == metadata["hashes"]["boot.nvram"],
                "Checkpoint NVRAM differs")
        targets.append((folder / DISK, metadata["diskBytes"], metadata["hashes"][DISK]))
    report = publish_receipt(R2)
    directory = C_ROOT / f"native-settle-{R2}"
    require(Path(report["scratch"]) == directory, "r2 publication path differs")
    targets.append((directory / DISK, report["retainedFiles"]["childBytes"], report["retainedFiles"]["childSHA256"]))
    failed = json.loads((PHOTOS / "landist-r2-r3-native-offline.json").read_bytes())["r3Attempt"]
    require(failed["attempt"] == FAILED and failed["releaseId"] is None and not failed["publishAttempted"]
            and failed["windowsStopCode"] == "VHD BOOT INITIALIZATION FAILED", "Not the approved failed QA child")
    targets.append((C_ROOT / f"r1-loopback-{FAILED}" / DISK, failed["childBytes"], None))
    return targets


def free_bytes():
    return {"C": shutil.disk_usage(C_ROOT).free, "E": shutil.disk_usage(E_ROOT).free}


def main():
    with exclusive(), guarded_parent():
        require(not RECEIPT.exists(), "Refusing to overwrite compression evidence")
        targets = approved_targets()
        paths = [path for path, _, _ in targets] + [R3_DISK]
        strictly_offline(paths)
        for path in paths:
            backing_chain(path)
        before = named_protected()
        report = {"operation": "host-ntfs-file-compression", "freeBefore": free_bytes(), "files": [],
                  "protectedPIDsBefore": before, "r3": str(R3_DISK), "r3DirectColdParentVerified": True}
        kernel = native_functions()
        try:
            for path, size, expected in targets:
                strictly_offline(paths)
                report["files"].append(compress(kernel, path, size, expected))
                print(json.dumps(report["files"][-1]), flush=True)
        finally:
            report["freeAfter"] = free_bytes()
            report["protectedPIDsAfter"] = named_protected()
            save_json(RECEIPT, report)
        require(report["protectedPIDsAfter"] == before, "Protected PID changed")


if __name__ == "__main__":
    main()
