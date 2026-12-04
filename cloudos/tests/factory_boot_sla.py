"""Verify a reviewed six-click Windows boot Logo evidence batch; never operate the VM."""

import argparse
import hashlib
import importlib.util
import json
import re
import stat
from pathlib import Path

from factory_gui_boot import MAX_NVRAM_BYTES, WINDOWS_LOADER, firmware_windows


_legacy_spec = importlib.util.spec_from_file_location("factory_gui_evidence", Path(__file__).with_name("factory-gui-evidence.py"))
legacy = importlib.util.module_from_spec(_legacy_spec)
_legacy_spec.loader.exec_module(legacy)

MS = 1_000_000
LIMIT_MS = 5000
MAX_CLOCK_BRACKET_NS = 2_000 * MS
MAX_FRAME_SPAN_NS = 250 * MS
CLOCK_DRIFT_PPM = 500
MODES = ("keep", "restore")
ACTIVE = r"\CloudOS\Boot\active.vhdx"
DIGEST = re.compile(r"[a-f0-9]{64}")
IDENTIFIER = re.compile(r"[a-zA-Z0-9][a-zA-Z0-9_-]{0,79}")
GUID = re.compile(r"[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}")
RECOVERY = re.compile(r"recovery-" + GUID.pattern + r"\.vhdx")
POWER_ON = re.compile(r"\bVMX_PowerOn: VMX build\b")
INPUT_ERRORS = (OSError, ValueError, KeyError, TypeError, IndexError, AttributeError, OverflowError, RecursionError)
need = legacy.need


def matches(pattern, value):
    return isinstance(value, str) and pattern.fullmatch(value) is not None


def integer(value, minimum=0):
    need(type(value) is int and minimum <= value < 2**63, "Invalid integer evidence field")
    return value


def bounds(record):
    lower, upper = integer(record["lowerNs"]), integer(record["upperNs"])
    need(lower <= upper, "Reversed host monotonic interval")
    return lower, upper


def upper_ms(start, stop):
    return (stop[1] - start[0] + MS - 1) // MS


def regular_path(directory, filename):
    need(isinstance(filename, str) and re.fullmatch(r"[A-Za-z0-9_.-]+(?:/[A-Za-z0-9_.-]+)*", filename),
         "Invalid relative artifact path")
    path = directory
    for part in filename.split("/"):
        need(part not in (".", "..") and not part.endswith("."), "Invalid artifact path segment")
        path /= part
        info = path.lstat()
        need(not stat.S_ISLNK(info.st_mode) and not getattr(info, "st_file_attributes", 0) & stat.FILE_ATTRIBUTE_REPARSE_POINT,
             f"Linked evidence path: {filename}")
    return path


def read_bytes(directory, filename, limit=1 << 20):
    path = regular_path(directory, filename)
    info = path.stat()
    need(stat.S_ISREG(info.st_mode) and 0 < info.st_size <= limit, f"Invalid evidence file: {filename}")
    with path.open("rb") as stream:
        payload = stream.read(limit + 1)
    need(len(payload) == info.st_size, f"Evidence changed while reading: {filename}")
    return payload


def artifact(directory, record, limit=1 << 20):
    payload = read_bytes(directory, record["file"], limit)
    need(hashlib.sha256(payload).hexdigest() == record["sha256"], f"Evidence digest mismatch: {record['file']}")
    return payload


def json_artifact(directory, record):
    return legacy.p3_json(artifact(directory, record))


def json_file(directory, name):
    return legacy.p3_json(read_bytes(directory, name, 8 << 20))


def verify_png(directory, record):
    payload = artifact(directory, record, 32 << 20)
    need(record["file"].lower().endswith(".png") and payload.startswith(b"\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")
         and payload.endswith(b"\x00\x00\x00\x00IEND\xaeB`\x82") and len(payload) > 45, f"Invalid PNG evidence: {record['file']}")


def identity(data, batch, attempt_id):
    need(data["runId"] == batch["runId"] and data["attemptId"] == attempt_id, "Foreign run or attempt identity")


def click_clock(capture):
    click = bounds(capture["click"])
    utc = integer(capture["click"]["utcBeforeNs"], 1), integer(capture["click"]["utcAfterNs"], 1)
    need(0 <= utc[1] - utc[0] <= MAX_CLOCK_BRACKET_NS and click[1] - click[0] <= MAX_CLOCK_BRACKET_NS
         and abs((utc[1] - utc[0]) - (click[1] - click[0])) <= 50 * MS, "Unusable host UTC/click clock anchors")
    return click, utc


def utc_to_monotonic(window, click, utc):
    distance = max(abs(window[0] - utc[1]), abs(window[1] - utc[0]))
    drift = (distance * CLOCK_DRIFT_PPM + 999_999) // 1_000_000
    return click[0] + window[0] - utc[1] - drift, click[1] + window[1] - utc[0] + drift


def trace_covers_logo(handoff_data, capture, events, click_event, logo):
    _, _, efi_at, _, _, _, _, coverage, signals, _ = handoff_data
    click, utc = click_clock(capture)
    need(logo[1] <= utc_to_monotonic((coverage[1], coverage[1]), click, utc)[0], "Frozen VMware log does not cover the Logo")
    need(not any(moment > efi_at and utc_to_monotonic((moment, moment + MS - 1), click, utc)[0] <= logo[1]
                 for moment, _, _ in signals), "Another EFI selection or reset may have intervened before the Logo")
    delta = max(0, logo[1] - click[0])
    latest = utc[1] + delta + (delta * CLOCK_DRIFT_PPM + 999_999) // 1_000_000
    need(not any(legacy.controls_between(events, (click_event,), utc[0], latest)), "Host intervention or other input may have preceded the Logo")


def verify_visual(directory, capture, review, efi):
    need(review["method"] == "manual-review" and review["source"] == "vmware-console"
         and isinstance(review["reviewer"], str) and review["reviewer"].strip(), "Missing independent visual review")
    need(review["classification"] == "windows-boot-logo", f"No confirmed Windows boot Logo: {review['classification']}")
    click, _ = click_clock(capture)
    frames = capture["frames"]
    need(isinstance(frames, list) and 4 <= len(frames) <= 120_000, "Incomplete console frame sequence")
    indexed, verified = {}, set()
    last_seq, last_window = None, None
    for frame in frames:
        seq, window = integer(frame["seq"]), bounds(frame)
        need(window[1] - window[0] <= MAX_FRAME_SPAN_NS, "Console frame timing bracket is too wide")
        need((last_seq is None and seq == 0) or (last_seq is not None and seq == last_seq + 1
             and last_window[0] < window[0] and last_window[1] <= window[0]),
             "Missing, overlapping or unordered console frame records")
        need(last_window is None or window[1] - last_window[0] <= MAX_FRAME_SPAN_NS, "Gap in continuous console frame evidence")
        key = frame["file"], frame["sha256"]
        if key not in verified:
            verify_png(directory, frame)
            verified.add(key)
        indexed[seq] = frame, window
        last_seq, last_window = seq, window
    need(bounds(frames[0])[1] < click[0], "Capture must begin before the click")
    previous, first, following = (integer(review[field]) for field in ("previousSeq", "logoSeq", "followingSeq"))
    need(previous + 1 == first == following - 1 and all(seq in indexed for seq in (previous, first, following)),
         "Expected preceding, first Logo and following console frames")
    previous_frame, _ = indexed[previous]
    logo_frame, logo = indexed[first]
    need(click[1] <= efi[0] <= efi[1] <= logo[0], "Logo frame is not provably from after this click and Windows EFI selection")
    need(previous_frame["sha256"] != logo_frame["sha256"], "Previous frame is identical to the annotated first Logo")
    return logo


def check_batch(rows):
    errors = []
    if len(rows) != 6 or len({row["attemptId"] for row in rows}) != 6:
        errors.append("Exactly six distinct release attempts are required; retries cannot replace failures")
    for mode in MODES:
        group = [row for row in rows if row["mode"] == mode]
        if len(group) != 3 or not {"cold", "windows-restart"} <= {row["entry"] for row in group}:
            errors.append(f"{mode} requires three attempts covering cold and normal Windows restart entries")
    if not all(row["perfOK"] and row["functionalOK"] for row in rows):
        errors.append("Not every recorded attempt passed performance and functional verification")
    return errors


def file_id(record):
    return integer(record["mft_segment"], 1), integer(record["mft_sequence"], 1)


def observation(record):
    return {key: record[key] for key in ("path", "exists", "contents")}


def verify_windows(guest, run, attempt_id, mode, fixture, seed, active, retained):
    need(type(guest.get("schemaVersion")) is int and guest["schemaVersion"] == 2 and guest.get("runId") == run
         and guest.get("attemptId") == attempt_id and guest.get("phase") == mode and guest.get("ok") is True,
         "Windows probe is legacy, failed, or not bound to this run, attempt and mode")
    need(guest["boot"]["nativeVhd"] is True and guest["boot"]["systemDrive"].lower() == "c:\\"
         and guest["windows"]["editionId"] == "EnterpriseS" and guest["windows"]["build"] == "19044", "Not the requested native VHD LTSC 2021")
    explorer = guest["explorer"]
    need(integer(explorer["pid"], 1) and integer(explorer["consoleSessionId"], 1) == integer(explorer["sessionId"], 1)
         and explorer["windowStation"] == "WinSta0" and explorer["desktop"] == "Default"
         and explorer["path"].lower() == r"c:\windows\explorer.exe" and matches(re.compile(r"[a-fA-F0-9]+"), explorer["taskbarWindow"])
         and int(explorer["taskbarWindow"], 16) > 0, "Windows interactive Explorer/taskbar was not observed")
    original = observation(seed["windows"]["marker"])
    need(original["exists"] is True and original["contents"] == f"{run}/{attempt_id}", "Missing unique pre-click marker")
    expected = original if mode == "keep" else {**original, "exists": False, "contents": None}
    for source in (guest, active["windows"]):
        observed = observation(source["marker"])
        need(observed == expected and observed["exists"] is expected["exists"], "Windows and offline disk marker observations disagree with mode")
    baseline = observation(fixture)
    need(baseline["exists"] is True and isinstance(baseline["contents"], str) and baseline["contents"], "Missing baseline control file")
    for source in (guest, seed["windows"], active["windows"]):
        observed = observation(source["fixture"])
        need(observed["exists"] is True and observed == baseline, "Baseline control file changed")
    if mode == "keep":
        need(file_id(seed) == file_id(active) and retained is None, "Keep did not reuse the same working child")
    else:
        need(retained is not None and file_id(seed) == file_id(retained) != file_id(active)
             and observation(retained["windows"]["marker"]) == original and retained["windows"]["marker"]["exists"] is True,
             "Restore did not retain the original marked child")
    return legacy.instant(explorer["observedAtUtc"])


def verify_windows_serial(serial, guest, guest_sha256):
    prefix = f"{guest['runId']} attemptId={guest['attemptId']} "
    phase = f"phase={guest['phase']} "
    progress = prefix + phase + "result=WAIT_EXPLORER"
    results = [line for line in serial.splitlines()
               if line.startswith(prefix) and " result=" in line and line != progress and not line.startswith(progress + " ")]
    need(len(results) == 1, "Expected exactly one terminal Windows serial result for this run and attempt")
    expected = prefix + phase + "result=PASS windows=EnterpriseS 21H2 build=19044."
    explorer = guest["explorer"]
    marker = "present" if guest["marker"]["exists"] else "absent"
    tail = (f" explorerPid={explorer['pid']} session={explorer['sessionId']} marker={marker} nativeVhd=true"
            f" guestSha256={guest_sha256}")
    need(re.fullmatch(re.escape(expected) + r"[0-9]+ ui=[A-Za-z0-9-]+ computer=[A-Za-z0-9_-]+" + re.escape(tail), results[0]) is not None,
         "Windows serial result does not corroborate the mode, interactive probe and exact guest receipt bytes")


def verify_receipt(receipt, batch, mode, firmware):
    fields = {"schemaVersion", "event", "recordedAt", "systemId", "mode", "bootNext", "verification", "sealGeneration"}
    if mode == "restore":
        fields.add("recovery")
    need(type(receipt["schemaVersion"]) is int and receipt["schemaVersion"] == 2 and receipt["event"] == "boot-handoff-verified"
         and receipt["verification"] == "sealed-metadata" and receipt["systemId"] == "win10-ltsc" and receipt["mode"] == mode
         and receipt["sealGeneration"] == batch["sealGeneration"] and receipt["bootNext"] == firmware["windowsBoot"] and set(receipt) == fields,
         "Not a matching sealed-metadata P3 receipt and BootNext readback")
    need((mode == "keep" and "recovery" not in receipt) or (mode == "restore" and matches(RECOVERY, receipt.get("recovery"))),
         "Invalid P3 recovery artifact name")


def verify_p3(directory, review, batch, mode):
    extraction = json_artifact(directory, review["p3Extraction"])
    root = extraction["p3"]
    need(type(extraction["schemaVersion"]) is int and extraction["schemaVersion"] == 1 and extraction["run"] == batch["runId"]
         and extraction["diskGuid"] == batch["diskGuid"] and type(root["number"]) is int and root["number"] == 3
         and root["partUuid"] == batch["p3PartUuid"] and root["label"] == "CLOUDOS" and root["clean"] is True,
         "P3 extraction is not from the clean enrolled CloudOS root")
    receipt_bytes = artifact(directory, review["receipt"], 4097)
    nvram_bytes = artifact(directory, review["nvram"], MAX_NVRAM_BYTES)
    receipt_meta = extraction["receipts"][mode]
    need(receipt_meta["path"] == f"/var/lib/cloudos-factory-native/last-{mode}.json", "Wrong P3 receipt source path")
    for key, metadata, payload in (("receipt", receipt_meta, receipt_bytes), ("nvram", extraction["nvram"], nvram_bytes)):
        need(metadata["sha256"] == review[key]["sha256"] and type(metadata["bytes"]) is int and metadata["bytes"] == len(payload),
             f"{key} does not match the independent P3 extraction")
    return legacy.p3_json(receipt_bytes), firmware_windows(nvram_bytes, batch["esp"]), legacy.instant(extraction["capturedAtUtc"])


def verify_boot_audit(directory, review, batch):
    audit = json_artifact(directory, review["bootAudit"])
    identity(audit, batch, review["attemptId"])
    need(audit["diskGuid"] == batch["diskGuid"] and audit["espPartUuid"] == batch["esp"]["id"]
         and audit["loader"].casefold() == WINDOWS_LOADER.casefold(), "Windows loader/ESP is not on the enrolled disk")
    for key in ("device", "osdevice"):
        target = audit[key]
        need(target["partUuid"] == batch["p4PartUuid"] and target["path"].casefold() == ACTIVE.casefold(),
             f"BCD {key} does not bind to P4 active.vhdx")
    bcd = artifact(directory, audit["bcd"], 32 << 20)
    need(bcd.startswith(b"regf") and audit["bcd"]["sha256"] == batch["bcdSha256"], "BCD hive differs from the enrolled BCD")
    need(matches(GUID, audit["parentLinkage"]), "Missing active VHDX parent linkage")
    return audit


def firmware_trace(directory, descriptor, batch):
    lines = artifact(directory, descriptor, 64 << 20).decode("utf-8", "replace").splitlines()
    vm = legacy.vmware_identity(lines, batch["vmx"])
    need(vm[1] == batch["vmBiosUuid"].casefold(), "VMware trace BIOS UUID differs from the enrolled VM")
    coverage, signals = legacy.firmware_records(lines)
    need(coverage is not None, "No timestamped VMware trace")
    return lines, vm, coverage, signals


def verify_handoff(directory, review, batch, capture, events, click_event):
    mode = capture["mode"]
    need(any(kiosk in click_event["wmclass"].lower() for kiosk in ("admin-client", "cloudos", "electron")), "X11 pointer did not reach the CloudOS kiosk")
    click, utc = click_clock(capture)
    pointer = legacy.host_bracket(click_event)
    need(utc[0] <= pointer[0] < pointer[1] <= utc[1] + 999, "Capture click anchors do not enclose the actual X11 input event")
    ready = legacy.one(events, lambda event: event["event"] == "x11-root-capture"
                       and event.get("label") == capture["attemptId"] + "-ready", "prepared CloudOS menu capture")
    need(ready["sha256"] == review["ready"]["sha256"], "Prepared CloudOS screenshot is not from the pointer trace")
    verify_png(directory, review["ready"])
    offset = legacy.correlate_clock(ready, click_event)
    _, vm, coverage, signals = firmware_trace(directory, review["firmware"], batch)
    receipt, firmware, extracted = verify_p3(directory, review, batch, mode)
    verify_receipt(receipt, batch, mode, firmware)
    audit = verify_boot_audit(directory, review, batch)
    need(coverage[0] <= utc[0], "VMware log does not cover the click")
    after_click = [signal for signal in signals if signal[0] > utc[1]]
    efi_at, _, description = next((signal for signal in after_click if signal[1] == "efi"), (0, "", ""))
    need(0 < efi_at < extracted < batch["finishedUtc"] and description == firmware["description"] and "windows boot manager" in description.lower(),
         "First EFI selection after the click is not the bound Microsoft Windows Boot Manager")
    trace = [signal for signal in signals if utc[0] <= signal[0] <= efi_at]
    need([signal for signal in trace if signal[1] == "efi"] == [(efi_at, "efi", description)], "Ambiguous EFI handoff")
    reset, _, _ = legacy.one(trace, lambda signal: signal[1] == "guest-reset", "normal guest reset after the click")
    receipt_bounds = legacy.bound_p3_receipt(receipt, firmware, legacy.instant(click_event["guestUtc"]),
                                             (efi_at, description), offset)
    legacy.check_reset(trace, receipt_bounds[1], efi_at)
    need(not any(legacy.controls_between(events, (click_event,), utc[0], efi_at)), "Other input or host intervention before EFI selection")
    handoff = utc_to_monotonic((receipt_bounds[0], reset + MS - 1), click, utc)
    efi = utc_to_monotonic((efi_at, efi_at + MS - 1), click, utc)
    need(click[1] <= handoff[0] <= handoff[1] <= efi[0], "Cannot establish conservative click, durable handoff and EFI ordering")
    return handoff, efi, efi_at, audit, receipt, firmware, vm, coverage, signals, extracted


def verify_functional(directory, batch, capture, events, click_event, proof, handoff_data, logo):
    identity(proof, batch, capture["attemptId"])
    _, _, efi_at, audit, receipt, firmware, vm, coverage, signals, extracted = handoff_data
    baseline = batch["baseline"]
    legacy.validate_return_policy(firmware, baseline["firmware"])
    seed, after = (json_artifact(directory, proof[key]) for key in ("before", "after"))
    for disk in (seed, after):
        identity(disk, batch, capture["attemptId"])
        need(disk["diskGuid"] == batch["diskGuid"] and disk["p4PartUuid"] == batch["p4PartUuid"], "Offline proof is for a different disk")
    active, retained = after["active"], after.get("retained")
    need(file_id(active) == file_id(audit["active"]) and active["parent_linkage"] == audit["parentLinkage"] == baseline["parentLinkage"],
         "Boot audit active child differs from the offline active VHDX chain")
    need((retained is None and "recovery" not in receipt) or (retained is not None and retained["name"] == receipt.get("recovery")),
         "Offline retained child differs from the P3 receipt")
    if baseline["personalDisk"] is not None:
        need(seed["personalDisk"] == after["personalDisk"] == baseline["personalDisk"], "Optional personal disk changed")
    guest = json_artifact(directory, proof["guest"])
    guest_desktop = verify_windows(guest, batch["runId"], capture["attemptId"], capture["mode"], baseline["fixture"], seed["active"], active, retained)
    serial = artifact(directory, proof["serial"], 64 << 20).decode("utf-8", "replace")
    verify_windows_serial(serial, guest, proof["guest"]["sha256"])
    verify_png(directory, proof["desktop"])
    click, utc = click_clock(capture)
    desktop = legacy.instant(proof["desktopUtc"])
    need(efi_at < desktop <= coverage[1] and abs(desktop - guest_desktop) <= 10_000 * MS,
         "Interactive desktop is not bound to this EFI boot and host observation")
    need(not any(efi_at < moment <= desktop for moment, _, _ in signals)
         and not any(legacy.controls_between(events, (click_event,), utc[0], desktop)), "An intervening boot, reset or input invalidates the desktop")
    if logo is not None:
        need(logo[1] <= utc_to_monotonic((desktop, desktop + 999), click, utc)[0], "Desktop evidence precedes the Logo")
    entry, entry_vm, entry_coverage, entry_signals = firmware_trace(directory, proof["entryFirmware"], batch)
    need(vm == entry_vm and entry_coverage[0] < utc[0] <= entry_coverage[1], "Entry trace does not cover this VM and click")
    entry_at, _, target = max((row for row in entry_signals if row[1] == "efi" and row[0] < utc[0]), default=(0, "", ""))
    need(target == firmware["defaultDescription"] and not any(entry_at < moment <= utc[0] for moment, _, _ in entry_signals),
         "CloudOS did not start from its bound default EFI option before this click")
    kind = proof["entry"]
    if kind == "cold":
        powers = [legacy.instant(line.split()[0]) for line in entry if POWER_ON.search(line)]
        need(any(entry_coverage[0] <= moment < entry_at for moment in powers)
             and not any(kind == "efi" and moment < entry_at for moment, kind, _ in entry_signals)
             and not any(kind in ("guest-reset", "host-reset") and moment < entry_at for moment, kind, _ in entry_signals),
             "Cold entry is not a direct power-on into CloudOS")
    else:
        need(kind == "windows-restart", "Unknown CloudOS entry scenario")
        before = [row for row in entry_signals if row[0] < entry_at]
        windows_at = max((moment for moment, kind, target in before if kind == "efi" and target == firmware["description"]), default=0)
        need(windows_at > 0, "Warm entry lacks a previous Windows boot")
        legacy.check_reset([row for row in before if row[0] > windows_at], windows_at, entry_at)
        restart = json_artifact(directory, proof["entryRestart"])
        need(restart["runId"] == batch["runId"] and restart["source"] == "windows-ui-restart"
             and windows_at < legacy.instant(restart["requestedAtUtc"]) < entry_at, "Missing Windows normal-restart observation")
        verify_png(directory, restart["screenshot"])
    return_lines, return_vm, return_coverage, returns = firmware_trace(directory, proof["returnFirmware"], batch)
    returned = legacy.instant(proof["returnedUtc"])
    need(return_vm == vm and return_coverage[1] >= returned > desktop, "Missing observed default CloudOS return on this VM")
    need(batch["startedUtc"] <= legacy.instant(seed["capturedAtUtc"]) < utc[0] and returned < extracted
         and returned < legacy.instant(after["capturedAtUtc"]) < batch["finishedUtc"], "Offline disk observations do not bracket the attempt and return")
    observed = [row for row in returns if desktop < row[0] <= returned]
    return_at, _, return_target = legacy.one(observed, lambda row: row[1] == "efi", "CloudOS return EFI selection")
    need(return_target == firmware["defaultDescription"] and not any(POWER_ON.search(line) and desktop < legacy.instant(line.split()[0]) <= returned
                                                                      for line in return_lines), "Unexpected boot target or host power-on during Windows restart return")
    legacy.check_reset(observed, desktop, return_at)
    verify_png(directory, proof["returnedMenu"])
    return kind


def empty_attempt(attempt_id, mode=None):
    return {"attemptId": attempt_id, "mode": mode, "entry": None, "perfOK": False, "functionalOK": False,
            "clickToHandoffMsUpper": None, "handoffToEfiMsUpper": None, "efiToLogoMsUpper": None, "clickToLogoMsUpper": None,
            "logoEvidence": {"status": "missing-logo-evidence"}, "errors": []}


def verify_attempt(directory, batch, events, click_event, row, limit):
    try:
        capture_bytes = read_bytes(directory, "capture.json", 32 << 20)
        capture = legacy.p3_json(capture_bytes)
        identity(capture, batch, row["attemptId"])
        need(type(capture["schemaVersion"]) is int and capture["schemaVersion"] == 1 and capture["closed"] is True
             and capture["clock"] == "host-perf-counter-ns" and capture["vmTitle"] == batch["vmTitle"]
             and capture["mode"] == row["mode"], "Foreign, unfinished or invalid raw console capture")
        handoff_review = json_file(directory, "handoff.json")
        identity(handoff_review, batch, row["attemptId"])
        need(handoff_review["captureSha256"] == hashlib.sha256(capture_bytes).hexdigest(), "Handoff record is not bound to the raw capture")
        handoff_data = verify_handoff(directory, handoff_review, batch, capture, events, click_event)
        handoff, efi = handoff_data[:2]
        click, _ = click_clock(capture)
        row.update(clickToHandoffMsUpper=upper_ms(click, handoff), handoffToEfiMsUpper=upper_ms(handoff, efi))
    except INPUT_ERRORS as error:
        row["errors"].append(f"Capture/handoff: {error}")
        return
    try:
        proof = json_file(directory, "functional.json")
    except INPUT_ERRORS as error:
        proof = None
        row["errors"].append(f"Functional: {error}")
    logo = None
    try:
        review = json_file(directory, "review.json")
        identity(review, batch, row["attemptId"])
        need(review["captureSha256"] == handoff_review["captureSha256"] and review["referenceSha256"] == batch["reference"]["image"]["sha256"],
             "Review is not bound to this raw capture and native reference")
        if review["classification"] == "logo-not-observable":
            row["logoEvidence"]["status"] = "logo-not-observable"
        frames = {frame["seq"]: frame for frame in capture["frames"]}
        candidate = verify_visual(directory, capture, review, efi)
        trace_covers_logo(handoff_data, capture, events, click_event, candidate)
        first = frames[review["logoSeq"]]
        known_non_logo = [handoff_review["ready"]]
        if isinstance(proof, dict):
            known_non_logo.extend(proof[key] for key in ("desktop", "returnedMenu") if isinstance(proof.get(key), dict))
        need(all(first["sha256"] != image.get("sha256") for image in known_non_logo), "Annotated Logo is a known menu or desktop capture")
        logo = candidate
        row.update(efiToLogoMsUpper=upper_ms(efi, logo), clickToLogoMsUpper=upper_ms(click, logo),
                   logoEvidence={"status": "reviewed-windows-boot-logo", "reviewer": review["reviewer"],
                                 "captureSha256": review["captureSha256"], "referenceSha256": review["referenceSha256"],
                                 **{label: frames[review[key]] for label, key in (("previous", "previousSeq"), ("first", "logoSeq"), ("following", "followingSeq"))}})
        row["perfOK"] = row["clickToLogoMsUpper"] <= limit
        if not row["perfOK"]:
            row["errors"].append("Conservative click-to-Logo upper bound exceeds the limit")
    except INPUT_ERRORS as error:
        row["errors"].append(f"Logo: {error}")
    if proof is None:
        return
    try:
        row["entry"] = verify_functional(directory, batch, capture, events, click_event, proof, handoff_data, logo)
        row["functionalOK"] = True
    except INPUT_ERRORS as error:
        row["errors"].append(f"Functional: {error}")


def historical_report(directory, result):
    result["errors"].append("Missing Logo evidence: no reviewed logo-sla.json batch; historical EFI and desktop timings are not Logo timings")
    try:
        historical = json_file(directory, "acceptance.json")
    except FileNotFoundError:
        return
    result["historical"] = historical
    for mode, evidence in historical["modes"].items():
        result["attempts"].append(empty_attempt(evidence["clickLabel"], mode))
    for attempt in historical.get("failedPreflightAttempts", []):
        row = empty_attempt(attempt["clickLabel"], attempt["mode"])
        row["errors"].append(attempt["diagnostic"])
        result["attempts"].append(row)
    try:
        restart = json_file(directory, "windows-ui-restart.json")
    except FileNotFoundError:
        return
    result["historicalWindowsUiRestart"] = restart


def load_baseline(directory, batch):
    before, after = (json_artifact(directory, batch[key]) for key in ("baselineBefore", "baselineAfter"))
    for audit in (before, after):
        need(audit["runId"] == batch["runId"] and audit["diskGuid"] == batch["diskGuid"], "Foreign batch offline baseline")
    for key in ("baseSha256", "parentLinkage", "fixture", "personalDisk"):
        need(before[key] == after[key], f"Batch offline baseline changed: {key}")
    need(matches(DIGEST, before["baseSha256"]) and matches(GUID, before["parentLinkage"]), "Missing offline parent hash or linkage")
    before["firmware"] = firmware_windows(artifact(directory, before["nvram"], MAX_NVRAM_BYTES), batch["esp"])
    final_firmware = firmware_windows(artifact(directory, after["nvram"], MAX_NVRAM_BYTES), batch["esp"])
    legacy.validate_return_policy(final_firmware, before["firmware"])
    return before, after


def report(directory, limit=LIMIT_MS):
    result = {"limitMs": limit, "attempts": [], "errors": [], "perfOK": False, "functionalOK": False, "ok": False}
    try:
        if not (directory / "logo-sla.json").exists():
            historical_report(directory, result)
            return result
        batch = json_file(directory, "logo-sla.json")
        need(type(batch["schemaVersion"]) is int and batch["schemaVersion"] == 1 and matches(IDENTIFIER, batch["runId"]), "Invalid batch version/run identity")
        result["runId"] = batch["runId"]
        events = [legacy.p3_json(line) for line in artifact(directory, batch["host"], 32 << 20).splitlines() if line.strip()]
        need(events and all(row["run"] == batch["runId"] for row in events), "Missing or mixed-run host event ledger")
        clicks = [event for event in events if event["event"] == "x11-pointer" and isinstance(event.get("label"), str)
                  and event["label"].endswith("-start")]
        labels = {event["label"] for event in clicks}
        refused = {}
        for event in events:
            if event["event"] == "gui-preflight-failed":
                label = event.get("label")
                if isinstance(label, str) and label in labels:
                    refused[label] = event.get("diagnostic") or "no diagnostic supplied"
                else:
                    result["errors"].append("Recorded preflight failure without a matching start click")
        try:
            attempts_dir = regular_path(directory, "attempts")
            paths = {path.name for path in attempts_dir.iterdir()}
        except FileNotFoundError:
            attempts_dir, paths = directory / "attempts", set()
        except INPUT_ERRORS as error:
            attempts_dir, paths = None, set()
            result["errors"].append(f"Invalid attempts directory: {error}")
        unknown = paths - {label[:-6] for label in labels}
        for attempt_id in sorted(unknown):
            row = empty_attempt(attempt_id)
            row["errors"].append("No matching real X11 start click")
            result["attempts"].append(row)
        seen = set()
        work = []
        for click_event in clicks:
            attempt_id = click_event["label"][:-6]
            mode = attempt_id.split("-", 1)[0]
            row = empty_attempt(attempt_id, mode)
            result["attempts"].append(row)
            if mode not in MODES or not matches(IDENTIFIER, attempt_id) or attempt_id in seen:
                row["errors"].append("Invalid or duplicate start click label")
            elif click_event["label"] in refused:
                row["errors"].append(f"Recorded preflight failure: {refused[click_event['label']]}")
            else:
                work.append((row, click_event))
            seen.add(attempt_id)
        ids = (batch["diskGuid"], batch["esp"]["id"], batch["p3PartUuid"], batch["p4PartUuid"])
        need(all(matches(GUID, value) for value in ids) and len(set(ids)) == len(ids)
             and type(batch["esp"]["number"]) is int and batch["esp"]["number"] == 1
             and integer(batch["esp"]["first_lba"], 1) and integer(batch["esp"]["size_bytes"], 512) % 512 == 0
             and matches(DIGEST, batch["bcdSha256"]) and matches(DIGEST, batch["sealGeneration"]),
             "Missing enrolled disk/ESP/BCD or seal binding")
        need(all(isinstance(batch[key], str) and batch[key].strip() for key in ("vmTitle", "vmx", "vmBiosUuid")), "Missing enrolled VMware identity")
        reference = json_artifact(directory, batch["reference"])
        need(reference["runId"] == batch["runId"] and reference["vmTitle"] == batch["vmTitle"] and reference["diskGuid"] == batch["diskGuid"]
             and reference["source"] == "native-ltsc-direct-boot" and reference["classification"] == "windows-boot-logo", "Invalid native LTSC Logo reference")
        verify_png(directory, reference["image"])
        batch["reference"] = reference
        batch["baseline"], final = load_baseline(directory, batch)
        before_utc, after_utc = (legacy.instant(audit["capturedAtUtc"]) for audit in (batch["baseline"], final))
        batch["startedUtc"], batch["finishedUtc"] = before_utc, after_utc
        result["baseSha256"] = batch["baseline"]["baseSha256"]
        for row, click_event in work:
            try:
                pointer = legacy.host_bracket(click_event)
                need(before_utc < pointer[0] <= pointer[1] < after_utc, "Batch offline hash observations do not bracket the click")
                need(attempts_dir is not None, "Unusable attempts directory")
                attempt_dir = regular_path(attempts_dir, row["attemptId"])
                verify_attempt(attempt_dir, batch, events, click_event, row, limit)
            except INPUT_ERRORS as error:
                row["errors"].append(f"Attempt: {error}")
        result["errors"].extend(check_batch(result["attempts"]))
        rows = result["attempts"]
        complete = len(rows) == 6 and all(sum(row["mode"] == mode for row in rows) == 3 for mode in MODES)
        result["perfOK"] = complete and all(row["perfOK"] for row in rows)
        result["functionalOK"] = complete and all(row["functionalOK"] for row in rows)
        result["ok"] = not result["errors"] and result["perfOK"] and result["functionalOK"]
    except INPUT_ERRORS as error:
        result["errors"].append(f"Invalid or missing batch evidence: {error}")
    return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("evidence", type=Path)
    parser.add_argument("--limit-ms", type=int, default=LIMIT_MS, help="SLA ceiling in whole ms, at most 5000 (default: 5000)")
    args = parser.parse_args()
    if not 1 <= args.limit_ms <= LIMIT_MS:
        parser.error("--limit-ms must be between 1 and 5000")
    result = report(args.evidence, args.limit_ms)
    print(json.dumps(result, indent=2, ensure_ascii=True))
    return 0 if result["ok"] else 1


if __name__ == "__main__":
    raise SystemExit(main())
