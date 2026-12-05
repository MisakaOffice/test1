"""Boot one fresh writable copy of the preserved r1 child and capture its console."""

import argparse
import json
import os
import re
import secrets
import shutil
import subprocess
import sys
import time
from pathlib import Path

from landist_rc_migrate import CHILD, PROTECTED_VMXS, R1_RELEASE, await_marker, make_media, windows_receipt
from landist_rc_vmware import FINAL_PACKAGE, ISO, PARENT, PHOTOS, QEMU, ROOT, SOURCE, guarded_parent, stop_copy
from landist_windows_smoke import SERIAL_PATTERN, disk_sha256, inventory, require, vmrun, windows_vmx


RETAINED_HASH = "5a3b570726b1beaa257ec664302f28f87abb732c02064b4620c56e9b2248a786"
SETUP_LIMIT = 55
BOOT_LIMIT = 155
FREE_FLOOR = 18 << 30
CHILD_CAP = 1280 << 20


def tail(path, limit):
    if not path.exists():
        return ""
    with path.open("rb") as stream:
        content = stream.read(limit + 1)
    require(len(content) <= limit, f"Evidence exceeds size cap: {path.name}")
    return content.decode("utf-8", "replace")


def firmware_events(folder):
    return [line for line in tail(folder / "vmware.log", 2 << 20).splitlines()
            if "Guest: About to do EFI boot:" in line]


def transcript(folder, serial, nonce, vmx, report):
    until = time.monotonic() + (320 if report.get("probeMediaSha256") else BOOT_LIMIT)
    screenshot = None
    next_capture = 0
    captures = report["captureAttempts"]
    while time.monotonic() < until:
        require((folder / "rc1-child.vmdk").stat().st_size <= CHILD_CAP and shutil.disk_usage(folder).free >= FREE_FLOOR,
                "Child or host free-space budget exceeded")
        text = tail(folder / serial, 256 << 10)
        if re.search(rf"^LANDIST_FINAL_UPDATE_EXIT:{nonce}:[1-9][0-9]*\r?$", text, re.M):
            return "update-rejected"
        if os.path.normcase(vmx) not in inventory():
            report["poweredOffBeforeCleanup"] = True
            report["windowsMarker"] = windows_receipt(text, nonce)
            return "guest-powered-off"
        if screenshot is None and len(captures) < 2 and time.monotonic() >= next_capture:
            entries = firmware_events(folder)
            if any("Windows Boot Manager" in line for line in entries):
                suffix = f"-wgc{len(captures) + 1}"
                cmd = [sys.executable, "-B", str(Path(__file__).with_name("landist_windows_capture.py")), nonce, f"--suffix={suffix}"]
                try:
                    result = subprocess.run(cmd, capture_output=True, text=True, errors="replace", timeout=23)
                    detail = (result.stdout + result.stderr).strip()[-2500:]
                    captures.append({"exit": result.returncode, "detail": detail})
                    if result.returncode == 0:
                        screenshot = detail
                        report["screenshot"] = screenshot
                        print(f"Bound guest-only viewport: {screenshot}", flush=True)
                    else:
                        print(f"WGC: {detail}", flush=True)
                except subprocess.TimeoutExpired:
                    captures.append({"exit": None, "detail": "WGC subprocess exceeded 23 seconds"})
                next_capture = time.monotonic() + 5
        time.sleep(1)
    return "bounded-timeout"


def probe_iso(folder, nonce, native_probe=False):
    media = folder / "probe-files"
    media.mkdir()
    if native_probe:
        require(re.fullmatch(r"[0-9a-f]{24}", nonce), "Wrong native probe attempt")
        source = Path(__file__).with_name("landist_windows_probe.cs").read_text(encoding="ascii")
        require(source.count("LANDIST_ATTEMPT_PLACEHOLDER") == 1, "Native probe attempt cannot be bound")
        prepared = folder / "probe.cs"
        prepared.write_text(source.replace("LANDIST_ATTEMPT_PLACEHOLDER", nonce), encoding="ascii")
        compiler = Path(os.environ["WINDIR"]) / "Microsoft.NET/Framework64/v4.0.30319/csc.exe"
        subprocess.run([compiler, "/nologo", "/target:winexe", "/platform:x64", "/warnaserror+",
                        f"/out:{media / 'LandistProbe.exe'}", prepared], timeout=20, check=True)
    else:
        script = Path(__file__).with_name("landist_windows_mark.ps1").read_bytes()
        (media / "probe.ps1").write_bytes(script)
        command = '@echo off\r\nif /I not "%COMPUTERNAME%"=="CL-LTSC-1820" exit /b 1\r\n'
        command += ('"%SystemRoot%\\System32\\WindowsPowerShell\\v1.0\\powershell.exe" -NoLogo -NoProfile -Command '
                    f'"& ([scriptblock]::Create([IO.File]::ReadAllText(\'%~dp0probe.ps1\'))) -Attempt {nonce} -Revision r2"\r\n')
        command += 'if errorlevel 1 pause\r\n'
        (media / "qa.cmd").write_bytes(command.encode("ascii"))
    image = folder / "probe.iso"
    subprocess.run([ISO, "-quiet", "-J", "-r", "-V", "LANDIST_QA", "-o", image, media], timeout=15, check=True, capture_output=True)
    return disk_sha256(image, time.monotonic() + 10)


def run(restart_setup=False, guest_probe=False, localappdata_retry=False, settle=False, native_probe=False):
    require(ROOT.resolve() == ROOT and CHILD.resolve() == CHILD, "Unexpected scratch redirection")
    allocated = [candidate for candidate in ROOT.glob("r1-wgc-*") if not (candidate / "probe.iso").exists()]
    if guest_probe:
        prior = [candidate.name for candidate in ROOT.glob("r1-wgc-*") if (candidate / "probe.iso").exists()]
        if native_probe:
            timed_out = "023e0182c510e0e63562798d"
            previous = json.loads((PHOTOS / f"landist-r1-wgc-{timed_out}.json").read_bytes())
            require(set(prior) == {"r1-wgc-e64838424e68d95af6ddc33b", "r1-wgc-a090ab467f0b7360b9456059", f"r1-wgc-{timed_out}"}
                    and previous["outcome"] == "bounded-timeout" and previous["retainedR1Unchanged"]
                    and previous["windowsMarker"] is None, "The one native probe retry is not available")
        elif settle:
            previous = json.loads((PHOTOS / "landist-r1-wgc-a090ab467f0b7360b9456059.json").read_bytes())
            require(set(prior) == {"r1-wgc-e64838424e68d95af6ddc33b", "r1-wgc-a090ab467f0b7360b9456059"}
                    and previous["retainedR1Unchanged"] and previous["outcome"] == "update-rejected"
                    and "device or resource busy" in previous["installedTail"], "The bounded NBD retry is not available")
        elif localappdata_retry:
            previous = json.loads((PHOTOS / "landist-r1-wgc-e64838424e68d95af6ddc33b.json").read_bytes())
            require(prior == ["r1-wgc-e64838424e68d95af6ddc33b"] and previous["retainedR1Unchanged"]
                    and previous["windowsMarker"] is None, "The one marker-directory retry is not available")
        else:
            require(not prior, "The guest probe run was already allocated")
    else:
        require(not allocated or restart_setup and len(allocated) == 1, "The one retained-r1 retry was already allocated")
    retained = CHILD / "r1-retained"
    source = retained / "rc1-child.vmdk"
    firmware = retained / "boot.nvram"
    require(source.resolve() == source and firmware.resolve() == firmware, "Retained paths redirected")
    receipt = json.loads((PHOTOS / "landist-rc-r1-retained.json").read_bytes())
    require(Path(receipt["snapshot"]) == source and receipt["childSha256"] == RETAINED_HASH and receipt["bytes"] == 59113472
            and receipt["packageSha256"] == FINAL_PACKAGE and receipt["releaseId"] == R1_RELEASE, "Retained r1 receipt differs")
    required = FREE_FLOOR + (2 << 30) + CHILD_CAP + (160 << 20)
    require(shutil.disk_usage(ROOT).free >= required, "Insufficient headroom for one sparse child and staging media")
    baseline = inventory()
    require(os.path.normcase(CHILD / "rc1.vmx") not in baseline, "Existing dirty draft must remain stopped")
    require(not any(Path(path).parent.name.startswith("r1-wgc-") for path in baseline), "Previous independent QA VM must remain stopped")
    require(not native_probe or not any((item / "probe.cs").exists() for item in ROOT.glob("r1-wgc-*")), "A native probe was already staged")
    nonce = "817a7b36a08ef549c77142ad" if restart_setup else secrets.token_hex(12)
    folder = ROOT / ("r1-wgc-" + nonce)
    disk = folder / "rc1-child.vmdk"
    vmx = folder / "rc1.vmx"
    serial = f"serial-migration-installed-{nonce}.log"
    setup_serial = f"serial-setup-{nonce}{'-retry' if restart_setup else ''}.log"
    report = {"nonce": nonce, "scratch": str(folder), "packageSha256": FINAL_PACKAGE, "retainedR1Sha256": RETAINED_HASH,
              "baselineInventory": sorted(baseline), "capacityFloorBytes": FREE_FLOOR, "childCapBytes": CHILD_CAP,
              "poweredOffBeforeCleanup": False, "windowsMarker": None, "captureAttempts": []}
    bios = re.search(r'^uuid\.bios = "[0-9a-f -]{47}"$', (SOURCE / "CloudOS-Logo-Measurement.vmx").read_text(encoding="utf-8"), re.M)
    require(bios is not None and bios[0] == 'uuid.bios = "56 4d 18 60 24 12 04 40-8b 00 18 20 20 26 12 04"', "Wrong firmware identity")
    settings = windows_vmx().replace('"ltsc.vmdk"', '"rc1-child.vmdk"').replace('"independent-nonpersistent"', '"independent-persistent"')
    settings = settings.replace('memsize = "4096"', 'memsize = "2048"')
    settings = settings.replace('uuid.action = "create"', bios[0] + '\nuuid.action = "keep"')
    settings = settings.replace('displayName = "CloudOS LAN QA Offline LTSC Copy"', f'displayName = "CloudOS LAN QA Draft {nonce}"')
    print(f"One isolated r1 replay: {folder}", flush=True)
    with guarded_parent():
        require(disk_sha256(source, time.monotonic() + 20) == RETAINED_HASH, "Retained child digest mismatch")
        if restart_setup:
            previous = json.loads((PHOTOS / f"landist-r1-wgc-{nonce}.json").read_bytes())
            require(allocated == [folder] and folder.resolve() == folder and disk.resolve() == disk
                    and not list(folder.glob("*.lck")) and not list(folder.glob("*.vmss"))
                    and os.path.normcase(vmx) not in baseline and not (folder / serial).exists()
                    and previous["error"] == "Disposable migration exceeded scratch budget"
                    and "LANDIST_MIGRATION_SETUP" not in previous["setupTail"], "This is not the untouched setup attempt")
        else:
            folder.mkdir()
        try:
            if native_probe:
                report["probeMediaSha256"] = probe_iso(folder, nonce, native_probe=True)
            if not restart_setup:
                with source.open("rb") as retained_file, disk.open("xb") as working_file:
                    shutil.copyfileobj(retained_file, working_file, 4 << 20)
            require(disk_sha256(disk, time.monotonic() + 20) == RETAINED_HASH, "Working child digest mismatch")
            chain = json.loads(subprocess.run([QEMU, "info", "--output=json", "--backing-chain", disk], check=True,
                                              capture_output=True, timeout=20).stdout)
            require([Path(layer["filename"]) for layer in chain] == [disk, PARENT], "Working child is not independent of the retained snapshot")
            media = folder / "setup" / "stage.iso" if restart_setup else make_media(folder / "setup", nonce, final=True, update=True, settle=settle)
            setup = settings.replace('firmware = "efi"', 'firmware = "bios"').replace('"serial.log"', f'"{setup_serial}"')
            setup = setup.replace('memsize = "2048"', 'memsize = "1024"')
            vmx.write_text(setup + f'ide0:0.present = "TRUE"\nide0:0.deviceType = "cdrom-image"\n'
                           f'ide0:0.fileName = "{media.relative_to(folder).as_posix()}"\nide0:0.startConnected = "TRUE"\n'
                           'bios.bootOrder = "cdrom"\n', encoding="ascii")
            staged = await_marker(vmx, setup_serial, f"LANDIST_MIGRATION_SETUP:{nonce}:", SETUP_LIMIT, graceful=True,
                                  child_cap=CHILD_CAP, free_floor=FREE_FLOOR)
            require(f"LANDIST_MIGRATION_SETUP:{nonce}:0" in staged, "Isolated P3 staging did not succeed")
            (folder / "boot.nvram").write_bytes(firmware.read_bytes())
            if guest_probe:
                if not native_probe:
                    report["probeMediaSha256"] = probe_iso(folder, nonce)
                settings += ('ide0:0.present = "TRUE"\nide0:0.deviceType = "cdrom-image"\n'
                             'ide0:0.fileName = "probe.iso"\nide0:0.startConnected = "TRUE"\n')
            vmx.write_text(settings.replace('"serial.log"', f'"{serial}"'), encoding="ascii")
            vmrun("start", vmx, "gui")
            report["outcome"] = transcript(folder, serial, nonce, vmx, report)
        except (OSError, ValueError, subprocess.SubprocessError) as error:
            report["outcome"] = "harness-error"
            report["error"] = str(error)
        finally:
            if vmx.exists():
                stop_copy(vmx)
            report["currentInventory"] = sorted(inventory())
            report["protectedVMsPreserved"] = (baseline & PROTECTED_VMXS) <= set(report["currentInventory"])
            report["retainedR1Unchanged"] = disk_sha256(source, time.monotonic() + 20) == RETAINED_HASH
            report["firmwareEvents"] = firmware_events(folder)
            full = tail(folder / serial, 256 << 10)
            report["stockWindowsLines"] = [line for line in full.splitlines() if SERIAL_PATTERN.fullmatch(line.encode("utf-8"))]
            report["installedTail"] = full[-13000:]
            report["setupTail"] = tail(folder / setup_serial, 128 << 10)[-3000:]
            report["childBytes"] = disk.stat().st_size if disk.exists() else 0
            report["freeBytesAfter"] = shutil.disk_usage(folder).free
            evidence = PHOTOS / f"landist-r1-wgc-{nonce}{'-retry' if restart_setup else ''}.json"
            with evidence.open("x", encoding="utf-8") as stream:
                stream.write(json.dumps(report, indent=2) + "\n")
    print(f"{report['outcome']}: {evidence}")
    return report


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--run-one-retained-r1-retry", action="store_true")
    mode.add_argument("--continue-untouched-setup", action="store_true")
    mode.add_argument("--run-one-guest-probe", action="store_true")
    mode.add_argument("--retry-probe-with-localappdata", action="store_true")
    mode.add_argument("--retry-probe-after-nbd-busy", action="store_true")
    mode.add_argument("--run-one-native-console-probe", action="store_true")
    args = parser.parse_args()
    try:
        result = run(args.continue_untouched_setup,
                     args.run_one_guest_probe or args.retry_probe_with_localappdata or args.retry_probe_after_nbd_busy or args.run_one_native_console_probe,
                     args.retry_probe_with_localappdata, args.retry_probe_after_nbd_busy or args.run_one_native_console_probe,
                     args.run_one_native_console_probe)
        raise SystemExit(0 if result["windowsMarker"] and result["poweredOffBeforeCleanup"] and result["protectedVMsPreserved"]
                         and result["retainedR1Unchanged"] else 1)
    except (OSError, ValueError, subprocess.SubprocessError) as error:
        parser.exit(1, f"{error}\n")
