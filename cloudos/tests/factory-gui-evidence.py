"""Validate the independent Windows, pointer, firmware and disk records of a GUI run."""

import argparse
import datetime as dt
import hashlib
import json
import ntpath
import re
import stat
from pathlib import Path


NANOSECONDS = 10**9
EPOCH = dt.datetime(1970, 1, 1, tzinfo=dt.timezone.utc)
SCREEN_LIFETIME_NS = 180 * NANOSECONDS
MAX_CLOCK_DRIFT_PPM = 500
START_LABEL = re.compile(r"(keep|restore)(?:-[a-z0-9]+)*-start")
FROZEN_TRACE = re.compile(r"[0-9]+-before-[a-z0-9-]+-vmware\.log")
HOST_INTERVENTION = re.compile(
    r"power-on|power-off|power-cycle|configure|partition-image-verified|preflight-maintenance-stop|guest-shutdown|suspend|resume|"
    r"(?:[a-z]+-)*(?:reset|restart|reboot)(?:-[a-z]+)*"
)
GUEST_RESET = re.compile(r"\bthe guest has requested that the virtual machine be (?:hard )?reset\b", re.I)
DEVICE_RESET = re.compile(r"\bDEVICE:\s+Resetting device ['\"]ALL['\"]", re.I)
CPU_RESET = re.compile(r"\bvcpu-0\s+CPU reset: hard\b", re.I)
GUEST_POWER_OFF = "The guest has requested that the virtual machine be powered off."
HOST_RESET = re.compile(r"\bVMAutomationReset\b|\bMKS\s+Reset\b|\breset requested by (?:the )?(?:host|user)\b|"
                        + re.escape(GUEST_POWER_OFF.rstrip(".")), re.I)
EFI_BOOT = "About to do EFI boot: "
RETURN_POWER_ON = "gui-return-after-restore"
RETURN_READY = "return-after-restore-ready"
RETURN_FIRMWARE = "return-after-restore-firmware"


def need(condition, message):
    if not condition:
        raise ValueError(message)


def instant(value):
    need(isinstance(value, str), "Evidence must have an RFC3339 UTC timestamp")
    stamp = re.fullmatch(r"([0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2})(?:\.([0-9]{1,9}))?(?:Z|\+00:00)", value)
    need(stamp is not None, "Evidence must have an RFC3339 UTC timestamp")
    elapsed = dt.datetime.fromisoformat(stamp[1] + "+00:00") - EPOCH
    return (elapsed.days * 86400 + elapsed.seconds) * NANOSECONDS + int((stamp[2] or "").ljust(9, "0"))


def utc_text(nanoseconds):
    seconds, fraction = divmod(nanoseconds, NANOSECONDS)
    return f"{(EPOCH + dt.timedelta(seconds=seconds)):%Y-%m-%dT%H:%M:%S}.{fraction:09d}Z"


def host_bracket(event):
    need("sentAtUtc" in event, "Missing sentAtUtc; use fresh evidence from the instrumented pointer.py")
    start, end = instant(event["sentAtUtc"]), instant(event["timeUtc"])
    need(start <= end, "Invalid pointer host UTC bracket or reversed host clock")
    return start, end + 999


def host_elapsed(guest_elapsed):
    scale = 10**6
    slower = scale - MAX_CLOCK_DRIFT_PPM
    return guest_elapsed * scale // (scale + MAX_CLOCK_DRIFT_PPM), (guest_elapsed * scale + slower - 1) // slower


def correlate_clock(screen, click):
    screen_start, screen_end = host_bracket(screen)
    click_start, click_end = host_bracket(click)
    screen_guest, click_guest = instant(screen["guestUtc"]), instant(click["guestUtc"])
    guest_elapsed = click_guest - screen_guest
    need(guest_elapsed > 0, "CloudOS screenshot/click clock offsets disagree: guest clock did not advance")
    elapsed_low, elapsed_high = host_elapsed(guest_elapsed)
    earliest = max(click_start, screen_start + elapsed_low)
    latest = min(click_end, screen_end + elapsed_high)
    need(earliest <= latest, "CloudOS screenshot/click clock offsets disagree; a clock step or invalid evidence cannot be normalized")
    need(instant(screen["timeUtc"]) <= click_start and guest_elapsed < SCREEN_LIFETIME_NS
         and click_end - screen_start < SCREEN_LIFETIME_NS, "CloudOS screenshot is stale or not before the click")
    return click_guest - latest, click_guest - earliest


def host_window(guest_time, clock_offset):
    low, high = clock_offset
    return guest_time - high, guest_time - low


def receipt_host_window(receipt_guest, click_guest, clock_offset):
    click_earliest, click_latest = host_window(click_guest, clock_offset)
    elapsed_low, elapsed_high = host_elapsed(receipt_guest - click_guest)
    return click_earliest + elapsed_low, click_latest + elapsed_high


def one(rows, predicate, name):
    result = [row for row in rows if predicate(row)]
    need(len(result) == 1, f"Expected exactly one {name}")
    return result[0]


def same_file(left, right):
    return all(left[key] == right[key] for key in ("mft_segment", "mft_sequence"))


def p3_json(payload):
    def unique(pairs):
        result = {}
        for key, value in pairs:
            need(key not in result, f"Duplicate P3 JSON field: {key}")
            result[key] = value
        return result

    data = json.loads(payload.decode("utf-8"), object_pairs_hook=unique)
    need(isinstance(data, dict), "Expected a P3 JSON object")
    return data


def p3_bytes(directory, name, limit):
    path = directory / name
    info = path.lstat()
    need(stat.S_ISREG(info.st_mode) and not getattr(info, "st_file_attributes", 0) & stat.FILE_ATTRIBUTE_REPARSE_POINT
         and info.st_nlink == 1 and 0 < info.st_size <= limit, f"Invalid P3 evidence file: {name}")
    with path.open("rb") as stream:
        payload = stream.read(limit + 1)
    need(len(payload) == info.st_size, f"P3 evidence changed while reading: {name}")
    return payload


def p3_artifact(directory, name, source, metadata, limit):
    need(isinstance(metadata, dict) and metadata.get("path") == source, f"P3 source is missing or wrong for {name}")
    payload = p3_bytes(directory, name, limit)
    need(type(metadata.get("bytes")) is int and metadata["bytes"] == len(payload)
         and metadata.get("sha256") == hashlib.sha256(payload).hexdigest(), f"P3 evidence digest/size mismatch: {name}")
    return payload


def validate_p3_capture(directory, run, offline):
    from factory_gui_boot import MAX_NVRAM_BYTES, firmware_windows

    manifest = p3_json(p3_bytes(directory, "p3-extraction.json", 1 << 20))
    need(type(manifest.get("schemaVersion")) is int and manifest["schemaVersion"] == 1
         and manifest.get("run") == run and manifest.get("diskGuid") == offline["diskGuid"], "Foreign P3 extraction")
    p3 = manifest.get("p3")
    parts = offline["partitions"]
    esp = one(parts, lambda part: part["number"] == 1, "offline ESP")
    root = one(parts, lambda part: part["number"] == 3, "offline P3")
    need(isinstance(p3, dict) and type(p3.get("number")) is int and p3["number"] == 3
         and p3.get("partUuid") == root["id"] == "413e42ad-1124-4fd1-b24a-0b71a4381808"
         and root["type"] == "0fc63daf-8483-4772-8e79-3d69d8477de4"
         and p3.get("fsUuid") == "49252604-1820-4551-a202-000000000003" and p3.get("label") == "CLOUDOS" and p3.get("clean") is True,
         "P3 capture does not match the clean ext4 root in offline GPT evidence")
    nvram = p3_artifact(directory, "offline-nvram.bin", "gui-native.nvram", manifest.get("nvram"), MAX_NVRAM_BYTES)
    need(firmware_windows(nvram, esp) == manifest.get("firmware"), "P3 firmware summary differs from offline NVRAM")
    need(isinstance(manifest.get("receipts"), dict), "Missing P3 receipt provenance")
    return manifest


def validate_return_policy(firmware, before=None):
    need(firmware["defaultTarget"] == "cloudos", f"Offline BootOrder does not start with a bound CloudOS loader: {firmware['bootOrder']}")
    need(firmware["bootNext"] is None, f"Offline BootNext is still present ({firmware['bootNext']}); cannot establish return policy")
    if before is not None:
        need(before["defaultTarget"] == "cloudos" and before["bootNext"] is None, "Baseline is not disarmed with CloudOS first in BootOrder")
        need(all(firmware[key] == before[key] for key in ("bootOrder", "defaultLoader", "defaultDescription", "windowsBoot", "description")),
             "Offline BootOrder or registered loader identity changed since baseline")
    return {"defaultBoot": firmware["defaultBoot"], "defaultTarget": firmware["defaultTarget"], "bootOrder": firmware["bootOrder"],
            "bootNext": firmware["bootNext"], "bootOrderMatchesBaseline": True if before is not None else None, "returnObserved": False}


def read_p3_receipt(directory, manifest, mode, retained, *, require_sealed=False):
    name = f"last-{mode}.json"
    record = manifest["receipts"].get(mode)
    need(record is not None, f"P3 runtime receipt is missing: {name}")
    receipt = p3_json(p3_artifact(directory, name, f"/var/lib/cloudos-factory-native/{name}", record, 4097))
    fields = {"schemaVersion", "event", "recordedAt", "systemId", "mode", "bootNext", "verification"}
    if mode == "restore":
        fields.add("recovery")
    version = receipt.get("schemaVersion")
    need(type(version) is int and version in (1, 2), f"Invalid P3 {mode} receipt version")
    if require_sealed:
        need(version == 2, f"P3 {mode} fast-path evidence requires a v2 sealed-metadata receipt")
    verification = "offline-chain"
    if version == 2:
        verification = "sealed-metadata"
        fields.add("sealGeneration")
        generation = receipt.get("sealGeneration")
        need(isinstance(generation, str) and re.fullmatch(r"[0-9a-f]{64}", generation), f"Invalid P3 {mode} sealGeneration")
    need(set(receipt) == fields
         and receipt["event"] == "boot-handoff-verified" and receipt["systemId"] == "win10-ltsc"
         and receipt["mode"] == mode and receipt["verification"] == verification, f"Invalid P3 {mode} receipt schema or outcome")
    timestamp = receipt["recordedAt"]
    need(isinstance(timestamp, str) and timestamp.endswith("Z"), f"Invalid P3 {mode} receipt timestamp")
    instant(timestamp)
    boot_next = receipt["bootNext"]
    firmware = manifest["firmware"]
    need(isinstance(boot_next, str) and re.fullmatch(r"[0-9A-F]{4}", boot_next) and boot_next == firmware["windowsBoot"],
         f"P3 {mode} BootNext differs from the offline Windows EFI option")
    if mode == "restore":
        recovery = receipt["recovery"]
        need(isinstance(recovery, str) and re.fullmatch(r"recovery-[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}\.vhdx", recovery)
             and recovery == retained, "P3 restore recovery differs from the retained VHDX in the offline trace")
    return receipt


def bound_p3_receipt(receipt, firmware, click_guest, handoff, clock_offset):
    receipt_guest = instant(receipt["recordedAt"])
    need(click_guest < receipt_guest, f"P3 {receipt['mode']} receipt timestamp is not after the click")
    bounds = receipt_host_window(receipt_guest, click_guest, clock_offset)
    need(bounds[1] < handoff[0],
         f"P3 {receipt['mode']} receipt timestamp is not provably between the click and Windows EFI handoff")
    need(handoff[1].strip() == firmware["description"], f"P3 {receipt['mode']} Windows EFI option differs from the firmware trace")
    return bounds


def validate_p3_receipt(directory, manifest, mode, click_guest, handoff, retained, clock_offset, *, require_sealed=False):
    receipt = read_p3_receipt(directory, manifest, mode, retained, require_sealed=require_sealed)
    bound_p3_receipt(receipt, manifest["firmware"], click_guest, handoff, clock_offset)
    return receipt


def verify_capture(directory, screen):
    name = screen["label"] + ".png"
    payload = p3_bytes(directory, name, 32 << 20)
    need(payload.startswith(b"\x89PNG\r\n\x1a\n") and hashlib.sha256(payload).hexdigest() == screen["sha256"],
         f"CloudOS screenshot differs from capture: {name}")


def read_attempts(directory, events):
    attempts = {"keep": [], "restore": []}
    seen = set()
    for click in events:
        if click["event"] != "x11-pointer":
            continue
        label = click.get("label", "")
        match = START_LABEL.fullmatch(label)
        if match is None:
            continue
        need(label not in seen, f"Expected exactly one {label} GUI start click; duplicate attempt label")
        seen.add(label)
        prefix = label.removesuffix("-start")
        ready_label = prefix + "-ready"
        screen = one(events, lambda event: event["event"] == "x11-root-capture" and event.get("label") == ready_label,
                     f"{ready_label} prepared GUI")
        verify_capture(directory, screen)
        need(any(name in click["wmclass"].lower() for name in ("electron", "admin-client", "cloudos")), f"{label} did not reach the kiosk")
        offset = correlate_clock(screen, click)
        guest = instant(click["guestUtc"])
        attempts[match[1]].append({"prefix": prefix, "click": click, "screen": screen, "guest": guest,
                                   "offset": offset, "bounds": host_window(guest, offset)})
    return attempts


def controls_between(events, allowed, start, end):
    for event in events:
        if any(event is record for record in allowed):
            continue
        kind = event["event"]
        if kind == "x11-pointer":
            sent = instant(event.get("sentAtUtc", event["timeUtc"]))
            reply = instant(event["timeUtc"]) + 999
            if sent <= end and start <= reply:
                yield event
        elif HOST_INTERVENTION.fullmatch(kind) and start // 1000 <= instant(event["timeUtc"]) // 1000 and instant(event["timeUtc"]) <= end:
            yield event


def firmware_records(lines):
    first, last = None, None
    signals = []
    for line in lines:
        stamp = line.split(None, 1)
        if not stamp or not re.match(r"[0-9]{4}-[0-9]{2}-[0-9]{2}T", stamp[0]):
            continue
        moment = instant(stamp[0])
        first = moment if first is None else min(first, moment)
        last = moment if last is None else max(last, moment)
        if EFI_BOOT in line:
            signals.append((moment, "efi", line.split(EFI_BOOT, 1)[1].strip()))
        elif GUEST_RESET.search(line):
            signals.append((moment, "guest-reset", ""))
        elif DEVICE_RESET.search(line):
            signals.append((moment, "device-reset", ""))
        elif CPU_RESET.search(line):
            signals.append((moment, "cpu-reset", ""))
        elif HOST_RESET.search(line):
            signals.append((moment, "host-reset", ""))
    return (first, last) if first is not None else None, signals


def read_firmware_archive(directory, attempts, events):
    exact_names = {f"{attempt['prefix']}-firmware.log" for group in attempts.values() for attempt in group}
    exact_names.update(("keep-firmware.log", "restore-firmware.log"))
    archive = {}
    for path in sorted(directory.glob("*.log")):
        if path.name in exact_names or FROZEN_TRACE.fullmatch(path.name):
            coverage, signals = firmware_records(p3_bytes(directory, path.name, 64 << 20).decode("utf-8", "replace").splitlines())
            need(coverage is not None, f"No timestamped VMware records in {path.name}")
            archive[path.name] = {"coverage": coverage, "signals": signals}
    for event in events:
        if event["event"] == "guest-shutdown" and isinstance(event.get("firmware"), list):
            _, signals = firmware_records(event["firmware"])
            archive.setdefault("host.jsonl", {"coverage": None, "signals": []})["signals"].extend(signals)
    return archive


def trace_signals(archive, start, end):
    return sorted({signal for trace in archive.values() for signal in trace["signals"] if start <= signal[0] <= end})


def validate_failed_attempts(directory, events, attempts, archive):
    by_label = {item["click"]["label"]: (mode, item) for mode, group in attempts.items() for item in group}
    failed = {}
    for event in events:
        if event["event"] != "gui-preflight-failed":
            continue
        label, screenshot, diagnostic = event["label"], event["screenshot"], event["diagnostic"]
        need(label in by_label and label not in failed, f"Missing or ambiguous preflight failed click: {label}")
        need(event.get("firmwareHandoff") is False and isinstance(diagnostic, str) and diagnostic.strip(),
             f"Invalid preflight failure for {label}")
        need(isinstance(screenshot, str) and re.fullmatch(r"[a-z0-9][a-z0-9-]{0,49}\.png", screenshot),
             f"Invalid preflight error screenshot name for {label}")
        mode, attempt = by_label[label]
        screen = one(events, lambda row: row["event"] == "x11-root-capture" and row.get("label") == screenshot[:-4],
                     f"preflight error capture for {label}")
        verify_capture(directory, screen)
        screen_start, screen_end = host_bracket(screen)
        start, click_end = attempt["bounds"]
        stop = instant(event["timeUtc"])
        failure_offset = correlate_clock(attempt["screen"], screen)
        need(click_end < screen_start and screen_end <= stop and attempt["guest"] < instant(screen["guestUtc"])
             and host_window(instant(screen["guestUtc"]), failure_offset)[0] > click_end,
             f"Preflight error screenshot is not after its click: {label}")
        need(not any(controls_between(events, (attempt["click"],), start, stop)), f"A click or reset intervened before the preflight error for {label}")
        need(not trace_signals(archive, start, stop), f"Recorded preflight failure has an EFI boot or reset: {label}")
        boundary = failure_boundary(events, stop)
        if boundary is not None:
            need(not trace_signals(archive, stop + 1, boundary - 1),
                 f"Recorded preflight failure has a later EFI boot or reset before the next attempt: {label}")
        corroborated = any(trace["coverage"] and trace["coverage"][0] <= start and trace["coverage"][1] >= stop for trace in archive.values())
        failed[label] = {"mode": mode, "clickLabel": label, "readyLabel": attempt["screen"]["label"],
                         "clickHostUtcBounds": [utc_text(bound) for bound in attempt["bounds"]], "recordedAtUtc": event["timeUtc"],
                         "firmwareHandoff": False, "firmwareWindowCovered": corroborated, "screenshot": screenshot, "diagnostic": diagnostic}
    return failed


def failure_boundary(events, stop):
    candidates = []
    for event in events:
        kind = event["event"]
        if kind == "x11-pointer" and START_LABEL.fullmatch(event.get("label", "")):
            moment = host_bracket(event)[0]
        elif HOST_INTERVENTION.fullmatch(kind):
            moment = instant(event["timeUtc"])
            if kind == "guest-shutdown":
                _, signals = firmware_records(event.get("firmware", []))
                moment = min((when for when, signal, _ in signals if signal == "host-reset"), default=moment)
        else:
            continue
        if moment > stop:
            candidates.append(moment)
    return min(candidates, default=None)


def success_trace(archive, attempt, mode, desktop_at):
    start, click_end = attempt["bounds"]
    name = f"{attempt['prefix']}-firmware.log"
    if name not in archive:
        name = f"{mode}-firmware.log"
    trace = archive.get(name)
    need(trace is not None and trace["coverage"][0] <= start and trace["coverage"][1] >= desktop_at,
         f"Firmware archive does not cover click through Explorer for {attempt['click']['label']}")
    signals = trace_signals(archive, start, desktop_at)
    selected = [signal for signal in trace["signals"] if start <= signal[0] <= desktop_at]
    handoffs = [(moment, description) for moment, kind, description in selected if kind == "efi"]
    need(len(handoffs) == 1 and click_end < handoffs[0][0] < desktop_at and "windows boot manager" in handoffs[0][1].lower(),
         "Not one direct Windows EFI handoff after the bounded click")
    need([row for row in signals if row[1] == "efi"] == [(handoffs[0][0], "efi", handoffs[0][1])],
         "Conflicting or additional EFI handoff in frozen firmware evidence")
    need(len(selected) == len(set(selected)), f"Duplicate EFI or reset records in selected firmware archive: {name}")
    return name, handoffs[0], signals


def check_reset(signals, receipt_end, efi_at):
    counts = set()
    order = {"guest-reset": 0, "device-reset": 1, "cpu-reset": 2}
    previous = -1
    for moment, kind, _ in sorted((row for row in signals if row[1] != "efi"), key=lambda row: (row[0], order.get(row[1], -1))):
        need(receipt_end < moment <= efi_at and kind in order and kind not in counts and previous < order[kind],
             "An unexpected or additional firmware reset intervened")
        counts.add(kind)
        previous = order[kind]
    need("guest-reset" in counts, "Firmware archive does not show the required guest restart request")


def select_handoff(directory, mode, group, failed, archive, events, p3_directory, p3, baseline, stage, *, require_sealed=False):
    desktop_at = instant(stage["guest"]["explorer"]["observedAtUtc"])
    need(desktop_at < instant(p3["capturedAtUtc"]), "Final P3 extraction predates the accepted Windows desktop")
    retained = stage["retained"]["name"] if mode == "restore" else None
    receipt = read_p3_receipt(p3_directory, p3, mode, retained, require_sealed=require_sealed)
    eligible = [attempt for attempt in group if attempt["click"]["label"] not in failed]
    labels = [attempt["click"]["label"] for attempt in eligible]
    need(eligible, f"Expected exactly one {mode} GUI start click with a successful handoff; found none")
    need(len(eligible) == 1, f"Ambiguous {mode} GUI start clicks without a verified preflight failure: {', '.join(labels)}")
    attempt = eligible[0]
    click_earliest, click_latest = attempt["bounds"]
    need(click_latest < desktop_at, "Windows Explorer timestamp is not provably after the click")
    need(baseline is None or instant(baseline["capturedAtUtc"]) < instant(attempt["screen"]["sentAtUtc"]),
         "P3 baseline extraction is not before the accepted GUI attempt")
    need(not any(controls_between(events, (attempt["click"],), click_earliest, desktop_at)), "Host or a second click intervened between click and desktop")
    trace, handoff, signals = success_trace(archive, attempt, mode, desktop_at)
    receipt_bounds = bound_p3_receipt(receipt, p3["firmware"], attempt["guest"], handoff, attempt["offset"])
    check_reset(signals, receipt_bounds[1], handoff[0])
    need((directory / (mode + "-desktop.png")).read_bytes().startswith(b"\x89PNG\r\n\x1a\n"), "Windows desktop screenshot missing")
    return {"clickLabel": attempt["click"]["label"], "readyLabel": attempt["screen"]["label"], "firmwareLog": trace,
            "clickGuestUtc": attempt["click"]["guestUtc"], "clickHostUtcBounds": [utc_text(click_earliest), utc_text(click_latest)],
            "receiptHostUtcBounds": [utc_text(bound) for bound in receipt_bounds], "guestMinusHostOffsetNs": list(attempt["offset"]),
            "efiUtc": utc_text(handoff[0]), "explorerUtc": utc_text(desktop_at),
            "clickToExplorerSecondsBounds": [(desktop_at - click_latest) / NANOSECONDS, (desktop_at - click_earliest) / NANOSECONDS],
            "markerPresent": stage["guest"]["marker"]["exists"], "p3Receipt": receipt}


def vmware_identity(lines, vmx):
    paths = {ntpath.normcase(match[1].strip()) for line in lines if (match := re.search(r'\bvmx Config file: (.+)$', line, re.I))}
    need(paths == {ntpath.normcase(vmx)}, "Return firmware does not identify the same VM configuration as offline restore")
    values = {}
    for line in lines:
        match = re.search(r'\bvmx DICT\s+(firmware|uuid\.bios|sata0:0\.fileName|nvram|bios\.bootOrder|efi\.bootOrder)\s*=\s*"([^"]*)"', line, re.I)
        if match:
            values.setdefault(match[1].lower(), set()).add(match[2].lower())
    need(not ({"bios.bootorder", "efi.bootorder"} & values.keys()), "VMware boot order override invalidates the default return proof")
    required = ("firmware", "uuid.bios", "sata0:0.filename", "nvram")
    need(all(len(values.get(key, ())) == 1 for key in required) and values["firmware"] == {"efi"},
         "Firmware archives do not identify the same VM, disk and NVRAM")
    return tuple(next(iter(values[key])) for key in required)


def restore_shutdown(directory, events, run, stage, outcome, archive):
    shutdown = one(events, lambda row: row["event"] == "guest-shutdown" and row.get("label") == "restore", "restore guest shutdown")
    lines = p3_bytes(directory, outcome["firmwareLog"], 64 << 20).decode("utf-8", "replace").splitlines()
    off = one(shutdown["firmware"], lambda line: GUEST_POWER_OFF in line, "Windows guest power-off record")
    need(lines.count(off) == 1, "Windows guest shutdown is not corroborated by restore firmware")
    desktop_at, off_at = instant(outcome["explorerUtc"]), instant(off.split()[0])
    shutdown_at = instant(shutdown["timeUtc"])
    intervened = [signal for signal in trace_signals(archive, desktop_at, shutdown_at) if signal != (off_at, "host-reset", "")]
    need(desktop_at < off_at <= shutdown_at and not intervened,
         "Windows did not reach shutdown without an intervening reboot or EFI boot")
    prefix = f"{run} phase=restore shutdown="
    serial = p3_bytes(directory, "restore-serial.log", 64 << 20).decode("utf-8", "replace").splitlines()
    requests = [line.removeprefix(prefix) for line in serial if line.startswith(prefix)]
    clean_ntfs = all(int(volume["flags"], 16) & 1 == 0 for volume in (stage["active"]["ntfs"], stage["outerNtfs"]))
    need(requests == ["REQUEST shutdown.exe /s /t 0", "ACCEPTED exit=0"] and clean_ntfs,
         "Clean Windows shutdown is not supported by the serial and offline NTFS evidence")
    return shutdown, off_at, lines


def observe_return(directory, events, run, stage, outcome, p3, archive):
    power_ons = [row for row in events if row["event"] == "power-on" and row.get("label") == RETURN_POWER_ON]
    screens = [row for row in events if row["event"] == "x11-root-capture" and row.get("label") == RETURN_READY]
    freezes = [row for row in events if row["event"] == "firmware-log-frozen" and row.get("label") == RETURN_FIRMWARE]
    need(all(len(rows) <= 1 for rows in (power_ons, screens, freezes)), "Ambiguous optional cold-return records")
    log_name = RETURN_FIRMWARE + ".log"
    if not (power_ons and screens and freezes and (directory / log_name).exists()):
        return None
    power_on, screen, frozen = power_ons[0], screens[0], freezes[0]
    launch_at = instant(power_on["timeUtc"])
    start, end = host_bracket(screen)
    frozen_at = instant(frozen["timeUtc"])
    shutdown, off_at, restore_lines = restore_shutdown(directory, events, run, stage, outcome, archive)
    offline_audit = one(events, lambda row: row["event"] == "offline-audit" and row.get("stage") == "restore", "offline restore audit")
    shutdown_at, audit_at, p3_at = instant(shutdown["timeUtc"]), instant(offline_audit["timeUtc"]), instant(p3["capturedAtUtc"])
    need(shutdown_at < min(audit_at, p3_at) and max(audit_at, p3_at) < launch_at,
         "Cold power-on must be after the offline restore audit and final P3 capture")
    verify_capture(directory, screen)
    window = screen["window"]
    need(isinstance(window, list) and len(window) == 1 and isinstance(window[0], str)
         and any(kiosk in window[0].lower() for kiosk in ("electron", "admin-client", "cloudos")),
         "Cold-return capture does not show the CloudOS kiosk")
    instant(screen["guestUtc"])
    need(end < frozen_at, "Cold-return firmware was not frozen after the published screenshot")
    need(not any(controls_between(events, (shutdown, power_on), off_at, end)), "Host or pointer intervened during the cold-return proof")
    raw = p3_bytes(directory, log_name, 64 << 20)
    need(type(frozen.get("bytes")) is int and frozen["bytes"] == len(raw) and frozen.get("sha256") == hashlib.sha256(raw).hexdigest(),
         "Cold-return frozen firmware digest or length mismatch")
    lines = raw.decode("utf-8", "replace").splitlines()
    coverage, signals = firmware_records(lines)
    efi_at, _, description = one(signals, lambda signal: signal[1] == "efi", "CloudOS EFI boot in cold-return firmware")
    need(description == p3["firmware"]["defaultDescription"] and frozen.get("efi") == [line for line in lines if EFI_BOOT in line],
         "Cold-return EFI record does not match the bound CloudOS default or frozen event")
    need(coverage is not None and launch_at <= coverage[0] <= efi_at < start <= coverage[1] <= frozen_at,
         "Cold-return capture must be after the new EFI boot and the firmware log must reach the capture request")
    resets = [signal for signal in signals if signal[1] != "efi"]
    need(len(resets) <= 1 and all(moment < efi_at and kind == "cpu-reset" for moment, kind, _ in resets),
         "Unexpected reset or shutdown intervened in the cold-return firmware")
    external_signals = set(trace_signals(archive, off_at + 1, end)) - set(signals)
    need(not external_signals, "Another archived firmware boot or reset intervened in the cold-return proof")
    need(vmware_identity(lines, stage["vm"]) == vmware_identity(restore_lines, stage["vm"]), "Cold-return firmware is not from the same VM")
    return {"kind": "cold-power-on-after-clean-windows-shutdown", "windowsUiRestartObserved": False,
            "windowsShutdownUtc": utc_text(off_at), "powerOnUtc": power_on["timeUtc"], "efiUtc": utc_text(efi_at),
            "efiTarget": description, "captureHostUtcBounds": [utc_text(start), utc_text(end)],
            "screenshot": RETURN_READY + ".png", "firmwareLog": log_name}


def report(directory, p3_directory=None, p3_before=None, *, require_sealed=False):
    def read(name):
        return json.loads((directory / name).read_text(encoding="utf-8"))

    events = [json.loads(line) for line in (directory / "host.jsonl").read_text(encoding="utf-8").splitlines() if line.strip()]
    runs = {row["run"] for row in events}
    need(len(runs) == 1, "Mixed run identities in host evidence")
    run = runs.pop()
    stages = {stage: read(f"audit-{stage}.json") for stage in ("baseline", "seal", "seed", "keep", "restore")}
    result = {"run": run, "windows": {}, "modes": {}}
    for stage, data in stages.items():
        receipt = data["guest"]
        need(data["run"] == receipt["runId"] == run and data["stage"] == stage and receipt["ok"] is True,
             f"Foreign or failed {stage} evidence")
        need(data["diskGuid"] == stages["baseline"]["diskGuid"] and data["partitions"] == stages["baseline"]["partitions"],
             "Different outer disk/partitions between observations")
        need(receipt["boot"]["nativeVhd"] is True and receipt["boot"]["systemDrive"].lower() == "c:\\", "Not native Windows C:")
        need(receipt["windows"]["editionId"] == "EnterpriseS" and receipt["windows"]["build"] == "19044", "Not the requested LTSC")
        explorer = receipt["explorer"]
        need(explorer["pid"] > 0 and explorer["consoleSessionId"] == explorer["sessionId"] > 0 and explorer["windowStation"] == "WinSta0"
             and explorer["desktop"] == "Default" and explorer["path"].lower() == r"c:\windows\explorer.exe" and explorer["taskbarWindow"], "No interactive Explorer")
        marker, fixture = receipt["marker"], receipt["fixture"]
        need(marker["exists"] is (stage in ("seed", "keep")) and marker["contents"] == (run if marker["exists"] else None), "Marker observation mismatch")
        need(fixture == stages["baseline"]["guest"]["fixture"] and fixture["exists"], "Factory control file changed")
        if stage != "baseline":
            disk = data["active"]["windows"]
            for guest, cold in ((marker, disk["marker"]), (fixture, disk["fixture"])):
                need(all(guest[key] == cold[key] for key in ("path", "contents", "exists")), "Offline and guest observations differ")
    before, after = stages["keep"], stages["restore"]
    need(same_file(stages["seed"]["active"], before["active"]), "Keep switched away from the marked working child")
    need(same_file(before["active"], after["retained"]) and not same_file(before["active"], after["active"]), "Missing retained working child")
    need(after["retained"]["windows"]["marker"]["contents"] == run and not after["base"]["windows"]["marker"]["exists"], "No independent proof of rollback")
    hashes = {stages[stage]["base"]["sha256"] for stage in ("baseline", "seal", "restore")}
    need(len(hashes) == 1 and len(next(iter(hashes))) == 64, "Fixed parent contents changed")
    p3_directory = p3_directory if p3_directory is not None else directory / "p3"
    p3 = validate_p3_capture(p3_directory, run, after)
    need(p3_before is None or p3_before.resolve() != p3_directory.resolve(), "Return policy baseline must be a separate pre-handoff capture")
    baseline = validate_p3_capture(p3_before, run, after) if p3_before is not None else None
    result["returnPolicy"] = validate_return_policy(p3["firmware"], baseline["firmware"] if baseline is not None else None)
    attempts = read_attempts(directory, events)
    archive = read_firmware_archive(directory, attempts, events)
    failed = validate_failed_attempts(directory, events, attempts, archive)
    result["failedPreflightAttempts"] = sorted(failed.values(), key=lambda item: item["clickHostUtcBounds"][0])
    for mode in ("keep", "restore"):
        result["modes"][mode] = select_handoff(directory, mode, attempts[mode], failed, archive, events, p3_directory, p3, baseline,
                                               stages[mode], require_sealed=require_sealed)
    return_observation = observe_return(directory, events, run, after, result["modes"]["restore"], p3, archive)
    if return_observation is not None:
        result["returnPolicy"].update(returnObserved=True, returnObservation=return_observation)
    result.update(baseSHA256=next(iter(hashes)), retained=after["retained"]["name"], windows=after["guest"]["windows"], ok=True)
    return result


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("evidence", type=Path)
    parser.add_argument("--p3", type=Path, help="P3 extraction directory (default: <evidence>/p3)")
    parser.add_argument("--p3-before", type=Path, help="optional independent P3 extraction before both GUI handoffs, to compare BootOrder")
    parser.add_argument("--require-sealed", action="store_true", help="require v2 sealed-metadata receipts for both fast-path handoffs")
    args = parser.parse_args()
    try:
        print(json.dumps(report(args.evidence, args.p3, args.p3_before, require_sealed=args.require_sealed), indent=2, ensure_ascii=False))
    except (OSError, ValueError, KeyError, IndexError, TypeError) as error:
        parser.exit(1, f"NOT ACCEPTED: {error}\n")
