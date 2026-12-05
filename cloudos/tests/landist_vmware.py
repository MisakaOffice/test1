"""Bounded VMware COM1 smoke test: no disks, NICs, release images or external VMX files."""

import argparse
import json
import os
import re
import secrets
import shutil
import subprocess
import tempfile
import time
from pathlib import Path


MARKER_PREFIX = "CLOUDOS_LANDIST_VMWARE_FIXTURE:"
MAX_SERIAL = 64 * 1024
COMMAND_SECONDS = 12
MIN_FREE = 30 * 1024**3
PROBE_ALLOWANCE = 256 * 1024**2
VMRUN = Path("D:/VMWare/vmrun.exe")
SCRATCH = Path("E:/CloudOS-Landist-QA")


def run_command(args, timeout=COMMAND_SECONDS):
    return subprocess.run(args, stdin=subprocess.DEVNULL, capture_output=True, timeout=timeout, check=True,
                          encoding="utf-8", errors="replace", creationflags=getattr(subprocess, "CREATE_NO_WINDOW", 0)).stdout


def running_vms(output):
    lines = output.strip().splitlines()
    header = re.fullmatch(r"Total running VMs: (\d{1,4})", lines[0]) if lines else None
    paths = {os.path.normcase(line) for line in lines[1:]}
    if (not header or len(lines) - 1 != int(header[1]) or len(paths) != len(lines) - 1
            or any(not Path(path).is_absolute() or Path(path).suffix.lower() != ".vmx" for path in paths)):
        raise ValueError(f"Unrecognized VMware inventory: {output[:512]!r}")
    return paths


def boot_floppy(nonce):
    if not re.fullmatch(r"[0-9a-f]{32}", nonce):
        raise ValueError("Invalid COM1 probe nonce")
    setup = bytes.fromhex("fa 31c0 8ed8 8ed0 bc007c fb fc bafb03 b080 ee baf803 b001 ee baf903 30c0 ee "
                          "bafb03 b003 ee baf903 30c0 ee")
    emit = bytes.fromhex("ac 84c0 7412 88c3 bafd03 ec a820 74fb baf803 88d8 ee ebe9 fa f4 ebfd")
    address = (0x7C00 + len(setup) + 3 + len(emit)).to_bytes(2, "little")
    message = f"{MARKER_PREFIX}{nonce}\r\n\0".encode("ascii")
    sector = setup + b"\xbe" + address + emit + message
    return (sector.ljust(510, b"\0") + b"\x55\xaa").ljust(1440 * 1024, b"\0")


def vmx_text():
    return '\n'.join((
        '.encoding = "UTF-8"', 'config.version = "8"', 'virtualHW.version = "17"',
        'displayName = "CloudOS LAN QA diskless probe"', 'guestOS = "other"', 'firmware = "bios"',
        'memsize = "128"', 'numvcpus = "1"', 'floppy0.present = "TRUE"',
        'floppy0.fileType = "file"', 'floppy0.fileName = "probe.flp"', 'floppy0.startConnected = "TRUE"',
        'bios.bootOrder = "floppy"', 'serial0.present = "TRUE"', 'serial0.fileType = "file"',
        'serial0.fileName = "serial.log"', 'serial0.startConnected = "TRUE"', 'serial0.yieldOnMsrRead = "TRUE"',
        'ethernet0.present = "FALSE"', 'sharedFolder.maxNum = "0"', 'isolation.tools.hgfs.disable = "TRUE"',
        'usb.present = "FALSE"', 'sound.present = "FALSE"', 'uuid.action = "create"',
        'mainMem.useNamedFile = "FALSE"', 'log.keepOld = "0"', 'log.rotateSize = "262144"', '',
    ))


def wait_serial(path, nonce, timeout):
    marker = (MARKER_PREFIX + nonce).encode("ascii")
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        try:
            with path.open("rb") as stream:
                data = stream.read(MAX_SERIAL + 1)
        except FileNotFoundError:
            data = b""
        if len(data) > MAX_SERIAL:
            raise ValueError("VMware serial output exceeded 64 KiB")
        if any(line.removesuffix(b"\r") == marker for line in data.split(b"\n")[:-1]):
            return marker.decode("ascii")
        time.sleep(min(0.05, max(0, deadline - time.monotonic())))
    raise TimeoutError(f"VMware COM1 marker not seen within {timeout} seconds")


def smoke():
    if os.name != "nt":
        raise ValueError("VMware smoke requires the Windows host")
    import msvcrt

    if SCRATCH.resolve() != SCRATCH:
        raise ValueError("Refusing redirected VMware scratch directory")
    if shutil.disk_usage(SCRATCH.parent).free < MIN_FREE + PROBE_ALLOWANCE:
        raise ValueError("VMware scratch needs at least 30 GiB free after the 256 MiB probe allowance")
    SCRATCH.mkdir(exist_ok=True)
    guard = SCRATCH / "smoke.lock"
    if guard.is_symlink():
        raise ValueError("Refusing redirected VMware lock file")
    with guard.open("ab") as lock:
        msvcrt.locking(lock.fileno(), msvcrt.LK_NBLCK, 1)
        return locked_smoke()


def locked_smoke():
    def vmrun(*args):
        return run_command([VMRUN, "-T", "ws", *args])

    def list_vms():
        return running_vms(vmrun("list"))

    baseline = list_vms()
    if any(Path(path).is_relative_to(Path(os.path.normcase(SCRATCH))) for path in baseline):
        raise ValueError("A previous QA guest is still running; no second probe will start")
    if next(SCRATCH.glob("probe-*"), None) is not None:
        raise ValueError("Resolve the retained probe diagnostics before starting another attempt")
    attempt = Path(tempfile.mkdtemp(prefix="probe-", dir=SCRATCH))
    vmx = attempt / "probe.vmx"
    vmx_key = os.path.normcase(vmx)
    nonce = secrets.token_hex(16)
    completed = False
    started = False
    absent = False
    started_at = time.monotonic()
    try:
        (attempt / "probe.flp").write_bytes(boot_floppy(nonce))
        vmx.write_text(vmx_text(), encoding="ascii")
        try:
            started = True
            vmrun("start", vmx, "nogui")
            observation = wait_serial(attempt / "serial.log", nonce, 25)
        finally:
            if started:
                try:
                    vmrun("stop", vmx, "hard")
                except subprocess.CalledProcessError:
                    if vmx_key in list_vms():
                        raise
        after = list_vms()
        absent = vmx_key not in after
        if not absent or not baseline.issubset(after):
            raise RuntimeError("Disposable VM still running or running-VM baseline changed")
        result = {"evidenceClass": "diskless-bios-fixture-not-windows", "marker": observation,
                  "elapsedSeconds": round(time.monotonic() - started_at, 2), "before": sorted(baseline),
                  "after": sorted(after), "scratchFreeGiB": round(shutil.disk_usage(SCRATCH).free / 1024**3, 2)}
        completed = True
        return result
    finally:
        if completed and absent and attempt.resolve() == attempt and attempt.parent == SCRATCH:
            shutil.rmtree(attempt)
        else:
            print(f"Probe diagnostics retained at {attempt}; verify its VMware inventory before cleanup.", flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--run-diskless-smoke", action="store_true", required=True)
    parser.parse_args()
    try:
        print(json.dumps(smoke(), indent=2))
    except subprocess.CalledProcessError as error:
        parser.exit(1, f"VMware command failed ({error.returncode}): {error.stdout!s} {error.stderr!s}\n")
    except (ValueError, OSError, RuntimeError, subprocess.TimeoutExpired) as error:
        parser.exit(1, f"{error}\n")


if __name__ == "__main__":
    main()
