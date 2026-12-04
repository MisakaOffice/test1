import hashlib
import json
import struct
import subprocess
import sys
import tempfile
import unittest
import uuid
import zlib
from pathlib import Path


SCRIPT = Path(__file__).with_name("factory_boot_sla.py")
MS = 1_000_000
UTC = 1_796_396_400_000_000_000


def write_json(directory, name, data):
    return artifact(directory, name, json.dumps(data).encode())


def artifact(directory, name, data):
    (directory / name).write_bytes(data)
    return {"file": name, "sha256": hashlib.sha256(data).hexdigest()}


def png(directory, name, shade):
    def chunk(kind, data):
        return struct.pack(">I", len(data)) + kind + data + struct.pack(">I", zlib.crc32(kind + data))

    data = b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", struct.pack(">IIBBBBB", 1, 1, 8, 0, 0, 0, 0))
    data += chunk(b"IDAT", zlib.compress(bytes([0, shade]))) + chunk(b"IEND", b"")
    return artifact(directory, name, data)


class BootSlaTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)

    def gate(self):
        result = subprocess.run([sys.executable, "-B", str(SCRIPT), str(self.root), "--limit-ms", "5000"],
                                capture_output=True, text=True)
        self.assertIn(result.returncode, (0, 1), result.stderr)
        self.assertTrue(result.stdout, result.stderr)
        return result.returncode, json.loads(result.stdout)

    def test_historical_report_keeps_all_clicks_but_cannot_claim_logo_or_functional_pass(self):
        history = {"run": "legacy", "ok": True, "returnPolicy": {"returnObserved": True,
                   "returnObservation": {"windowsUiRestartObserved": False}},
                   "modes": {"keep": {"clickLabel": "keep-v5-start", "clickToExplorerSecondsBounds": [40, 41]},
                             "restore": {"clickLabel": "restore-v5-start", "efiUtc": "unused"}},
                   "failedPreflightAttempts": [{"mode": "keep", "clickLabel": "keep-start", "diagnostic": "failure"}]}
        write_json(self.root, "acceptance.json", history)
        code, report = self.gate()
        self.assertEqual(code, 1)
        self.assertEqual(report["historical"]["returnPolicy"], history["returnPolicy"])
        self.assertEqual({row["attemptId"] for row in report["attempts"]},
                         {"keep-start", "keep-v5-start", "restore-v5-start"})
        for row in report["attempts"]:
            self.assertIsNone(row["clickToLogoMsUpper"])
            self.assertEqual(row["logoEvidence"]["status"], "missing-logo-evidence")
            self.assertFalse(row["functionalOK"])

    def test_unbacked_summary_cannot_pass(self):
        write_json(self.root, "logo-sla.json", {"schemaVersion": 1, "perfOK": True, "functionalOK": True,
                                                 "attempts": [{"clickToLogoMsUpper": 1}] * 6})
        code, report = self.gate()
        self.assertEqual(code, 1)
        self.assertFalse(report["ok"])

    def visual_fixture(self, elapsed):
        start = 10_000 * MS
        blank = png(self.root, "before.png", 0)
        logo = png(self.root, "logo.png", 200)
        frames = [(lower, lower + 1, blank) for lower in range(-16, elapsed - 20, 16)]
        frames += [(elapsed - 20, elapsed - 19, blank), (elapsed - 1, elapsed, logo), (elapsed + 15, elapsed + 16, logo)]
        capture = {"schemaVersion": 1, "runId": "qa-01", "attemptId": "keep-1", "mode": "keep",
                   "vmTitle": "CloudOS GUI Native Acceptance", "clock": "host-perf-counter-ns", "closed": True,
                   "click": {"lowerNs": start, "upperNs": start + MS, "utcBeforeNs": UTC, "utcAfterNs": UTC + MS},
                   "frames": [{"seq": seq, "lowerNs": start + lower * MS, "upperNs": start + upper * MS, **image}
                              for seq, (lower, upper, image) in enumerate(frames)]}
        review = {"method": "manual-review", "reviewer": "Independent QA", "source": "vmware-console",
                  "classification": "windows-boot-logo", "previousSeq": len(frames) - 3, "logoSeq": len(frames) - 2, "followingSeq": len(frames) - 1}
        return capture, review

    def test_visual_bounds_use_capture_upper_and_click_lower(self):
        from factory_boot_sla import upper_ms, verify_visual

        for elapsed, expected in ((4000, True), (5000, True), (5001, False), (6000, False)):
            with self.subTest(elapsed=elapsed):
                capture, review = self.visual_fixture(elapsed)
                click = capture["click"]["lowerNs"], capture["click"]["upperNs"]
                logo = verify_visual(self.root, capture, review, (click[0] + 2000 * MS, click[0] + 2001 * MS))
                self.assertEqual(upper_ms(click, logo), elapsed)
                self.assertEqual(upper_ms(click, logo) <= 5000, expected)
        self.assertEqual(upper_ms((0, 100), (5000 * MS, 5000 * MS + 1)), 5001)

    def test_visual_rejects_stale_or_non_logo_frames_and_missing_bytes(self):
        from factory_boot_sla import verify_visual

        for invalid in ("vendor-logo", "logo-not-observable", "desktop", "stale", "missing", "duplicate-sha", "skip-seq", "lost-frames"):
            with self.subTest(invalid=invalid):
                capture, review = self.visual_fixture(4000)
                frames = capture["frames"]
                first = frames[review["logoSeq"]]
                click = capture["click"]["lowerNs"]
                if invalid == "stale":
                    first["lowerNs"] = click - 100
                elif invalid == "missing":
                    (self.root / "logo.png").unlink()
                elif invalid == "duplicate-sha":
                    frames[review["previousSeq"]].update(file=first["file"], sha256=first["sha256"])
                elif invalid == "skip-seq":
                    first["seq"] += 1
                elif invalid == "lost-frames":
                    frames[1:22] = []
                    for seq, frame in enumerate(frames):
                        frame["seq"] = seq
                    for key in ("previousSeq", "logoSeq", "followingSeq"):
                        review[key] -= 21
                else:
                    review["classification"] = invalid
                with self.assertRaises((OSError, ValueError)):
                    verify_visual(self.root, capture, review, (click + 2000 * MS, click + 2001 * MS))

    def test_batch_rejects_missing_mode_entry_coverage_retry_and_function_failure(self):
        from factory_boot_sla import check_batch

        rows = [{"mode": mode, "entry": entry, "attemptId": f"{mode}-{index}", "perfOK": True, "functionalOK": True}
                for mode in ("keep", "restore") for index, entry in enumerate(("cold", "windows-restart", "cold"))]
        self.assertEqual(check_batch(rows), [])
        self.assertTrue(check_batch(rows[:-1]))
        self.assertTrue(check_batch(rows + [{**rows[-1], "attemptId": "restore-retry"}]))
        rows[4]["entry"] = "cold"
        self.assertTrue(check_batch(rows))
        rows[4]["entry"] = "windows-restart"
        rows[0]["functionalOK"] = False
        self.assertTrue(check_batch(rows))

    def test_independent_function_requires_native_explorer_and_mode_specific_disk_observations(self):
        from factory_boot_sla import verify_windows

        fixture = {"path": "C:\\baseline.txt", "exists": True, "contents": "baseline"}
        marker = {"path": "C:\\marker.txt", "exists": False, "contents": None}
        saved_marker = {**marker, "exists": True, "contents": "qa-01/restore-1"}
        seed = {"mft_segment": 44, "mft_sequence": 1, "windows": {"fixture": fixture, "marker": saved_marker}}
        active = {"mft_segment": 44, "mft_sequence": 2, "windows": {"fixture": fixture, "marker": marker}}
        guest = {"schemaVersion": 2, "runId": "qa-01", "attemptId": "restore-1", "phase": "restore", "ok": True,
                 "boot": {"nativeVhd": True, "systemDrive": "C:\\"},
                 "windows": {"editionId": "EnterpriseS", "build": "19044"}, "fixture": fixture, "marker": marker,
                 "explorer": {"pid": 42, "sessionId": 1, "consoleSessionId": 1, "path": "C:\\Windows\\Explorer.EXE",
                              "desktop": "Default", "windowStation": "WinSta0", "taskbarWindow": "ff",
                              "observedAtUtc": "2026-12-04T13:00:40Z"}}
        self.assertIsInstance(verify_windows(guest, "qa-01", "restore-1", "restore", fixture, seed, active, seed), int)
        with self.assertRaisesRegex(ValueError, "native"):
            verify_windows({**guest, "boot": {**guest["boot"], "nativeVhd": False}},
                           "qa-01", "restore-1", "restore", fixture, seed, active, seed)
        with self.assertRaisesRegex(ValueError, "retain"):
            verify_windows(guest, "qa-01", "restore-1", "restore", fixture, seed, active, active)

    def test_complete_batch_and_late_desktop_pass_but_failures_cannot_disappear(self):
        self.make_batch()
        code, report = self.gate()
        self.assertEqual(code, 0, report)
        self.assertEqual([row["clickToLogoMsUpper"] for row in report["attempts"]], [4000] * 6)
        self.assertTrue(report["functionalOK"])
        (self.root / "attempts" / "restore-2" / "functional.json").unlink()
        code, report = self.gate()
        self.assertEqual(code, 1, report)
        self.assertEqual(len(report["attempts"]), 6)
        self.assertTrue(report["perfOK"])
        self.assertFalse(report["functionalOK"])
        self.assertTrue(report["attempts"][-1]["perfOK"])
        self.assertFalse(report["attempts"][-1]["functionalOK"])

    def test_complete_batch_rejects_desktop_frame_substitution_and_old_receipt(self):
        self.make_batch()
        path = self.root / "attempts" / "keep-0"
        (path / "first.png").write_bytes((path / "desktop.png").read_bytes())
        path2 = self.root / "attempts" / "keep-1"
        (path2 / "receipt.json").write_bytes((path / "receipt.json").read_bytes())
        code, report = self.gate()
        self.assertEqual(code, 1, report)
        self.assertFalse(report["perfOK"])
        self.assertTrue(report["attempts"][0]["functionalOK"])
        self.assertIsNone(report["attempts"][0]["clickToLogoMsUpper"])
        self.assertIsNone(report["attempts"][1]["clickToLogoMsUpper"])

    def test_rehashed_desktop_can_never_be_the_logo_and_v1_receipt_stays_historical(self):
        self.make_batch()
        path = self.root / "attempts" / "keep-0"
        capture = json.loads((path / "capture.json").read_text())
        handoff = json.loads((path / "handoff.json").read_text())
        review = json.loads((path / "review.json").read_text())
        proof = json.loads((path / "functional.json").read_text())
        capture["frames"][review["logoSeq"]].update(proof["desktop"])
        handoff["captureSha256"] = review["captureSha256"] = write_json(path, "capture.json", capture)["sha256"]
        write_json(path, "handoff.json", handoff)
        write_json(path, "review.json", review)
        path2 = self.root / "attempts" / "keep-1"
        handoff2 = json.loads((path2 / "handoff.json").read_text())
        receipt = json.loads((path2 / "receipt.json").read_text())
        receipt.pop("sealGeneration")
        receipt.update(schemaVersion=1, verification="offline-chain")
        handoff2["receipt"] = write_json(path2, "receipt.json", receipt)
        write_json(path2, "handoff.json", handoff2)
        code, report = self.gate()
        self.assertEqual(code, 1, report)
        self.assertTrue(report["attempts"][0]["functionalOK"])
        self.assertFalse(report["attempts"][0]["perfOK"])
        self.assertIsNone(report["attempts"][0]["clickToLogoMsUpper"])
        self.assertIsNone(report["attempts"][1]["clickToLogoMsUpper"])

    def test_missing_attempt_directory_is_listed_and_unledgered_capture_is_not_ignored(self):
        self.make_batch()
        attempts = self.root / "attempts"
        (attempts / "keep-0").rename(attempts / "keep-extra")
        code, report = self.gate()
        self.assertEqual(code, 1, report)
        self.assertEqual(len(report["attempts"]), 7)
        self.assertIn("keep-extra", {row["attemptId"] for row in report["attempts"]})
        self.assertIn("keep-0", {row["attemptId"] for row in report["attempts"]})

    def test_windows_success_boolean_without_serial_corroboration_is_functional_failure_only(self):
        self.make_batch()
        path = self.root / "attempts" / "keep-0"
        proof = json.loads((path / "functional.json").read_text())
        proof.pop("serial")
        write_json(path, "functional.json", proof)
        code, report = self.gate()
        self.assertEqual(code, 1, report)
        self.assertTrue(report["attempts"][0]["perfOK"])
        self.assertFalse(report["attempts"][0]["functionalOK"])

    def test_raw_restore_probe_cannot_be_replayed_in_another_attempt(self):
        from factory_boot_sla import verify_windows

        fixture = {"path": r"C:\baseline.txt", "exists": True, "contents": "baseline"}
        marker = {"path": r"C:\marker.txt", "exists": False, "contents": None}
        seed = {"mft_segment": 44, "mft_sequence": 1,
                "windows": {"fixture": fixture, "marker": {**marker, "exists": True, "contents": "qa-01/restore-2"}}}
        active = {"mft_segment": 45, "mft_sequence": 1, "windows": {"fixture": fixture, "marker": marker}}
        guest = {"schemaVersion": 2, "runId": "qa-01", "attemptId": "restore-1", "phase": "restore", "ok": True,
                 "boot": {"nativeVhd": True, "systemDrive": "C:\\"},
                 "windows": {"editionId": "EnterpriseS", "build": "19044"}, "fixture": fixture, "marker": marker,
                 "explorer": {"pid": 42, "sessionId": 1, "consoleSessionId": 1, "path": r"C:\Windows\Explorer.EXE",
                              "desktop": "Default", "windowStation": "WinSta0", "taskbarWindow": "ff",
                              "observedAtUtc": "2026-12-04T13:00:40Z"}}
        with self.assertRaisesRegex(ValueError, "Windows probe.*attempt"):
            verify_windows(guest, "qa-01", "restore-2", "restore", fixture, seed, active, seed)
        guest.update(schemaVersion=1, attemptId="restore-2")
        with self.assertRaisesRegex(ValueError, "Windows probe.*attempt"):
            verify_windows(guest, "qa-01", "restore-2", "restore", fixture, seed, active, seed)
        guest.pop("attemptId")
        with self.assertRaisesRegex(ValueError, "Windows probe.*attempt"):
            verify_windows(guest, "qa-01", "restore-2", "restore", fixture, seed, active, seed)

    def test_batch_rejects_foreign_legacy_or_conflicting_serial_and_different_receipt_bytes(self):
        self.make_batch()
        for attempt_id, invalid in (("keep-0", "legacy"), ("keep-1", "duplicate"), ("keep-2", "conflicting"),
                                    ("restore-0", "foreign-attempt"), ("restore-1", "receipt-bytes")):
            path = self.root / "attempts" / attempt_id
            proof = json.loads((path / "functional.json").read_text())
            serial = (path / "windows-serial.log").read_bytes()
            if invalid == "legacy":
                serial = serial.splitlines()[-1].replace(b" attemptId=keep-0", b"").split(b" guestSha256=")[0] + b"\n"
            elif invalid == "duplicate":
                serial += serial.splitlines(keepends=True)[-1]
            elif invalid == "conflicting":
                serial += b"qa-batch attemptId=keep-2 phase=keep result=FAIL error=probe-disagreed\n"
            elif invalid == "foreign-attempt":
                serial = serial.replace(b"attemptId=restore-0", b"attemptId=restore-2")
            else:
                same_json = (path / "guest.json").read_bytes() + b"\n"
                proof["guest"] = artifact(path, "guest.json", same_json)
            proof["serial"] = artifact(path, "windows-serial.log", serial)
            write_json(path, "functional.json", proof)
        code, report = self.gate()
        self.assertEqual(code, 1, report)
        self.assertTrue(report["perfOK"])
        self.assertFalse(report["functionalOK"])
        self.assertEqual([row["functionalOK"] for row in report["attempts"]], [False] * 5 + [True])

    def test_raw_receipt_without_p3_extraction_provenance_is_not_accepted(self):
        self.make_batch()
        path = self.root / "attempts" / "keep-0"
        handoff = json.loads((path / "handoff.json").read_text())
        handoff.pop("p3Extraction")
        write_json(path, "handoff.json", handoff)
        code, report = self.gate()
        self.assertEqual(code, 1, report)
        self.assertIsNone(report["attempts"][0]["clickToLogoMsUpper"])

    def test_frame_after_second_efi_selection_is_not_the_clicked_boot_logo(self):
        self.make_batch()
        path = self.root / "attempts" / "keep-0"
        handoff = json.loads((path / "handoff.json").read_text())
        trace = (path / "boot.log").read_bytes()
        from factory_boot_sla import legacy

        stamp = legacy.utc_text(UTC + 103_000 * MS)
        trace = trace.splitlines(keepends=True)
        trace.insert(-1, f"{stamp} vmx About to do EFI boot: Windows Boot Manager\n".encode())
        handoff["firmware"] = artifact(path, "boot.log", b"".join(trace))
        write_json(path, "handoff.json", handoff)
        code, report = self.gate()
        self.assertEqual(code, 1, report)
        self.assertIsNone(report["attempts"][0]["clickToLogoMsUpper"])
        self.assertFalse(report["attempts"][0]["functionalOK"])

    def test_malformed_independent_data_fails_with_json_not_traceback(self):
        self.make_batch()
        path = self.root / "attempts" / "keep-0"
        handoff = json.loads((path / "handoff.json").read_text())
        audit = json.loads((path / "audit.json").read_text())
        audit["loader"] = 17
        handoff["bootAudit"] = write_json(path, "audit.json", audit)
        write_json(path, "handoff.json", handoff)
        code, report = self.gate()
        self.assertEqual(code, 1, report)
        self.assertEqual(len(report["attempts"]), 6)
        self.assertFalse(report["attempts"][0]["perfOK"])

    def test_a_different_vm_identity_at_the_same_vmx_path_is_not_accepted(self):
        self.make_batch()
        path = self.root / "attempts" / "keep-0"
        for filename, keys in (("handoff.json", ("firmware",)), ("functional.json", ("entryFirmware", "returnFirmware"))):
            data = json.loads((path / filename).read_text())
            for key in keys:
                name = data[key]["file"]
                data[key] = artifact(path, name, (path / name).read_bytes().replace(b'test-vm', b'swapped-vm'))
            write_json(path, filename, data)
        code, report = self.gate()
        self.assertEqual(code, 1, report)
        self.assertFalse(report["attempts"][0]["perfOK"])

    def test_host_ledger_failure_cannot_be_overwritten_by_a_complete_attempt_directory(self):
        self.make_batch()
        batch = json.loads((self.root / "logo-sla.json").read_text())
        host = (self.root / "host.jsonl").read_bytes()
        failure = {"run": "qa-batch", "event": "gui-preflight-failed", "label": "keep-0-start", "diagnostic": "request refused"}
        batch["host"] = artifact(self.root, "host.jsonl", host + b"\n" + json.dumps(failure).encode())
        write_json(self.root, "logo-sla.json", batch)
        code, report = self.gate()
        self.assertEqual(code, 1, report)
        self.assertFalse(report["attempts"][0]["perfOK"])
        self.assertIn("request refused", " ".join(report["attempts"][0]["errors"]))

    def make_batch(self):
        from factory_boot_sla import ACTIVE, WINDOWS_LOADER, legacy
        from factory_gui_boot import GLOBAL_EFI

        run, title, vmx = "qa-batch", "CloudOS GUI Native Acceptance", r"E:\VM\Factory.vmx"
        disk, p3_id, p4, parent = (str(uuid.uuid4()) for slot in range(4))
        esp = {"id": str(uuid.uuid4()), "number": 1, "first_lba": 2048, "size_bytes": 512 * 1024 * 1024}
        generation = "a" * 64
        fixture = {"exists": True, "path": r"C:\baseline.txt", "contents": "control"}
        windows, cloudos = "Windows Boot Manager", "CloudOS GUI Native Desktop"
        header = (f"vmx Config file: {vmx}\nvmx DICT firmware = \"efi\"\nvmx DICT uuid.bios = \"test-vm\"\n"
                  "vmx DICT sata0:0.fileName = \"disk.vmdk\"\nvmx DICT nvram = \"machine.nvram\"\n")

        def u(ms):
            return legacy.utc_text(UTC + ms * MS)

        def efi(target):
            return "About to do EFI boot: " + target

        def fw(directory, filename, messages):
            body = "".join(f"{u(ms)} vmx {message}\n" for ms, message in messages)
            return artifact(directory, filename, (header + body).encode())

        def variable(name, value):
            encoded = (name + "\0").encode("utf-16-le")
            return struct.pack("<16sIII", GLOBAL_EFI, 7, len(encoded) + len(value), len(encoded)) + encoded + value

        def option(title, loader):
            hd = struct.pack("<BBHIQQ16sBB", 4, 1, 42, 1, esp["first_lba"], esp["size_bytes"] // 512,
                             uuid.UUID(esp["id"]).bytes_le, 2, 2)
            loader = (loader + "\0").encode("utf-16-le")
            path = hd + struct.pack("<BBH", 4, 4, len(loader) + 4) + loader + b"\x7f\xff\x04\x00"
            return struct.pack("<IH", 1, len(path)) + (title + "\0").encode("utf-16-le") + path

        variables = variable("Boot0005", option(windows, WINDOWS_LOADER)) + variable("BootA182", option(cloudos, r"\EFI\CloudOS\shimx64.efi"))
        variables += variable("BootOrder", struct.pack("<HH", 0xA182, 5))
        store = b"VMWNVRAM" + struct.pack("<II", 0, len(variables)) + variables
        nvram = b"MRVN\x01\x00\x00\x00" + struct.pack("<8sI", b"EFI_NV\0\0", len(store)) + store
        nvram_root = artifact(self.root, "offline.nvram", nvram)
        baseline = {"runId": run, "diskGuid": disk, "baseSha256": "d" * 64, "parentLinkage": parent,
                    "fixture": fixture, "personalDisk": None, "nvram": nvram_root}
        ref = write_json(self.root, "reference.json", {"runId": run, "vmTitle": title, "diskGuid": disk,
                         "classification": "windows-boot-logo", "source": "native-ltsc-direct-boot", "image": png(self.root, "ref.png", 222)})
        before = write_json(self.root, "before.json", {**baseline, "capturedAtUtc": u(-1000)})
        after = write_json(self.root, "after.json", {**baseline, "capturedAtUtc": u(800_000)})
        events = []
        bcd_bytes = b"regf test fixture (not a captured BCD)"
        for index, mode in enumerate(("keep", "keep", "keep", "restore", "restore", "restore")):
            attempt_id = f"{mode}-{index % 3}"
            path = self.root / "attempts" / attempt_id
            path.mkdir(parents=True)
            offset = 100_000 * (index + 1)
            anchor = 100_000 * MS + offset * MS
            ident = {"runId": run, "attemptId": attempt_id}
            ready = png(path, "ready.png", 40)
            previous = png(path, "pre.png", 50)
            first = png(path, "first.png", 60)
            desktop = png(path, "desktop.png", 90)
            frames = [(lower, lower + 1, ready) for lower in range(-17, 3979, 16)]
            frames += [(3979, 3980, previous), (3999, 4000, first), (4015, 4016, first)]
            capture = write_json(path, "capture.json", {**ident, "schemaVersion": 1, "mode": mode, "vmTitle": title,
                                 "clock": "host-perf-counter-ns", "closed": True,
                                 "click": {"lowerNs": anchor, "upperNs": anchor + 10 * MS,
                                           "utcBeforeNs": UTC + offset * MS, "utcAfterNs": UTC + (offset + 10) * MS},
                                 "frames": [{"seq": seq, "lowerNs": anchor + lower * MS, "upperNs": anchor + upper * MS, **image}
                                            for seq, (lower, upper, image) in enumerate(frames)]})
            events.extend(({"run": run, "event": "x11-root-capture", "label": attempt_id + "-ready", "sentAtUtc": u(offset - 100),
                            "timeUtc": u(offset - 90), "guestUtc": u(offset - 95), "sha256": ready["sha256"]},
                           {"run": run, "event": "x11-pointer", "label": attempt_id + "-start", "sentAtUtc": u(offset + 2),
                            "timeUtc": u(offset + 8), "guestUtc": u(offset + 5), "wmclass": "tci-admin-client/tci-admin-client"}))
            marker = {"exists": True, "path": r"C:\marker.txt", "contents": f"{run}/{attempt_id}"}
            live_marker = marker if mode == "keep" else {**marker, "exists": False, "contents": None}
            old_child = {"mft_segment": 20 + index, "mft_sequence": 1, "parent_linkage": parent, "windows": {"marker": marker, "fixture": fixture}}
            recovery = f"recovery-{uuid.uuid4()}.vhdx"
            active = {**old_child, "mft_sequence": 1 if mode == "keep" else 2, "windows": {"marker": live_marker, "fixture": fixture}}
            retained = None if mode == "keep" else {**old_child, "name": recovery}
            receipt = write_json(path, "receipt.json", {"schemaVersion": 2, "event": "boot-handoff-verified", "systemId": "win10-ltsc",
                                 "mode": mode, "verification": "sealed-metadata", "sealGeneration": generation, "bootNext": "0005",
                                 "recordedAt": u(offset + 500), **({"recovery": recovery} if retained else {})})
            reset = "The guest has requested that the virtual machine be hard reset"
            firmware = fw(path, "boot.log", [(offset - 50, "start"), (offset + 1000, reset), (offset + 2000, efi(windows)), (offset + 41_000, "tail")])
            target = {"partUuid": p4, "path": ACTIVE}
            boot = write_json(path, "audit.json", {**ident, "diskGuid": disk, "espPartUuid": esp["id"], "loader": WINDOWS_LOADER,
                              "device": target, "osdevice": target, "bcd": artifact(path, "bcd", bcd_bytes), "parentLinkage": parent, "active": active})
            saved_nvram = artifact(path, "accepted.nvram", nvram)
            p3 = write_json(path, "p3-extraction.json", {"schemaVersion": 1, "run": run, "diskGuid": disk, "capturedAtUtc": u(offset + 48_000),
                            "p3": {"number": 3, "partUuid": p3_id, "label": "CLOUDOS", "clean": True},
                            "nvram": {"sha256": saved_nvram["sha256"], "bytes": len(nvram)},
                            "receipts": {mode: {"path": f"/var/lib/cloudos-factory-native/last-{mode}.json",
                                                "sha256": receipt["sha256"], "bytes": (path / receipt["file"]).stat().st_size}}})
            write_json(path, "handoff.json", {**ident, "captureSha256": capture["sha256"], "ready": ready, "firmware": firmware,
                       "nvram": saved_nvram, "receipt": receipt, "bootAudit": boot, "p3Extraction": p3})
            reference = json.loads((self.root / "reference.json").read_text())["image"]
            write_json(path, "review.json", {**ident, "captureSha256": capture["sha256"], "referenceSha256": reference["sha256"],
                       "reviewer": "QA fixtures", "method": "manual-review", "source": "vmware-console", "classification": "windows-boot-logo",
                       "previousSeq": len(frames) - 3, "logoSeq": len(frames) - 2, "followingSeq": len(frames) - 1})
            cold = index % 3 != 1
            entry_events = [(offset - 1000, "VMX_PowerOn: VMX build 123")] if cold else [(offset - 1000, efi(windows)), (offset - 750, reset)]
            entry_log = fw(path, "entry.log", [*entry_events, (offset - 500, efi(cloudos)), (offset + 11, "tail")])
            returned_log = fw(path, "return.log", [(offset + 40_000, "start"), (offset + 42_000, reset), (offset + 44_000, efi(cloudos)), (offset + 45_000, "tail")])
            records = {**ident, "diskGuid": disk, "p4PartUuid": p4}
            guest = {**ident, "schemaVersion": 2, "phase": mode, "ok": True, "boot": {"nativeVhd": True, "systemDrive": "C:\\"},
                     "windows": {"editionId": "EnterpriseS", "build": "19044"}, "fixture": fixture, "marker": live_marker,
                     "explorer": {"pid": 5, "sessionId": 1, "consoleSessionId": 1, "path": r"C:\Windows\Explorer.EXE",
                                  "desktop": "Default", "windowStation": "WinSta0", "taskbarWindow": "ff", "observedAtUtc": u(offset + 40_000)}}
            restart = write_json(path, "restart.json", {"runId": run, "source": "windows-ui-restart", "requestedAtUtc": u(offset - 800), "screenshot": png(path, "restart.png", 100)})
            guest_artifact = write_json(path, "guest.json", guest)
            serial = artifact(path, "windows-serial.log", (f"{run} attemptId={attempt_id} phase={mode} result=WAIT_EXPLORER\r\n"
                              f"{run} attemptId={attempt_id} phase={mode} result=PASS "
                              f"windows=EnterpriseS 21H2 build=19044.1288 ui=zh-CN computer=LTSC explorerPid=5 session=1 "
                              f"marker={'present' if mode == 'keep' else 'absent'} nativeVhd=true guestSha256={guest_artifact['sha256']}\r\n").encode())
            write_json(path, "functional.json", {**ident, "before": write_json(path, "seed.json", {**records, "active": old_child, "capturedAtUtc": u(offset - 1200)}),
                       "after": write_json(path, "after.json", {**records, "active": active, "retained": retained, "capturedAtUtc": u(offset + 48_000)}),
                       "serial": serial,
                       "guest": guest_artifact, "desktop": desktop, "desktopUtc": u(offset + 40_050),
                       "entry": "cold" if cold else "windows-restart", "entryFirmware": entry_log, "entryRestart": restart,
                       "returnFirmware": returned_log, "returnedUtc": u(offset + 44_500), "returnedMenu": png(path, "returned.png", 110)})
        host = artifact(self.root, "host.jsonl", "\n".join(json.dumps(row) for row in events).encode())
        write_json(self.root, "logo-sla.json", {"schemaVersion": 1, "runId": run, "vmTitle": title, "vmx": vmx, "vmBiosUuid": "test-vm", "diskGuid": disk, "esp": esp,
                   "p3PartUuid": p3_id, "p4PartUuid": p4, "sealGeneration": generation, "bcdSha256": hashlib.sha256(bcd_bytes).hexdigest(),
                   "host": host, "reference": ref, "baselineBefore": before, "baselineAfter": after})
