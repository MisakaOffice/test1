import hashlib
import io
import json
import os
import subprocess
import sys
import tempfile
import types
import unittest
from pathlib import Path
from unittest.mock import patch


SCRIPT = Path(__file__).with_name("factory_windows_qa_probe.py")
ISSUED = "2026-12-04T13:00:00Z"
BOOT = "2026-12-04T13:00:04Z"
NOW = "2026-12-04T13:00:40Z"


class WindowsQAProbeTests(unittest.TestCase):
    def control(self, mode="keep", **extra):
        return {"schemaVersion": 1, "runId": "qa-batch", "attemptId": f"{mode}-1", "mode": mode, "issuedAtUtc": ISSUED, **extra}

    def observation(self, mode):
        return {"boot": {"nativeVhd": True, "systemDrive": "C:\\"},
                "windows": {"editionId": "EnterpriseS", "displayVersion": "21H2", "build": "19044", "ubr": 1288,
                            "uiLanguage": "zh-CN", "machineName": "CL-LTSC"},
                "explorer": {"pid": 42, "sessionId": 1, "consoleSessionId": 1, "path": r"C:\Windows\Explorer.EXE",
                             "desktop": "Default", "windowStation": "WinSta0", "taskbarWindow": "ff", "observedAtUtc": NOW},
                "fixture": {"path": r"C:\CloudOS-gui-1820-baseline.txt", "exists": True, "contents": "baseline"},
                "marker": {"path": r"C:\CloudOS-gui-1820-marker.txt", "exists": mode == "keep",
                           "contents": "qa-batch/keep-1" if mode == "keep" else None}}

    def test_generated_bytes_interoperate_with_gate_for_both_modes(self):
        from factory_boot_sla import verify_windows, verify_windows_serial
        from factory_windows_qa_probe import build_evidence, parse_control

        for mode in ("keep", "restore"):
            with self.subTest(mode=mode):
                control = parse_control(json.dumps(self.control(mode)).encode())
                live = self.observation(mode)
                receipt, serial = build_evidence(control, live, BOOT, NOW)
                digest = hashlib.sha256(receipt).hexdigest()
                guest = json.loads(receipt)
                self.assertEqual(guest["attemptId"], f"{mode}-1")
                self.assertTrue(serial.endswith(f"guestSha256={digest}\r\n".encode()))
                verify_windows_serial(serial.decode(), guest, digest)
                seed = {"mft_segment": 21, "mft_sequence": 1, "windows": {"fixture": live["fixture"],
                        "marker": {**live["marker"], "exists": True, "contents": f"qa-batch/{mode}-1"}}}
                active = {**seed, "mft_segment": 21 if mode == "keep" else 22, "windows": live}
                verify_windows(guest, "qa-batch", f"{mode}-1", mode, live["fixture"], seed, active, seed if mode == "restore" else None)

    def test_untrusted_control_is_bounded_and_cannot_inject_or_choose_files(self):
        from factory_windows_qa_probe import parse_control

        for invalid in (self.control(runId="qa\nresult=PASS"), self.control(attemptId="../keep-1"),
                        self.control(attemptId="restore-1"), self.control(path=r"D:\personal.txt"),
                        self.control(schemaVersion=True), self.control(issuedAtUtc="not-a-timestamp")):
            with self.subTest(invalid=invalid), self.assertRaises(ValueError):
                parse_control(json.dumps(invalid).encode())
        duplicate = json.dumps(self.control()).replace('"runId": "qa-batch"', '"runId":"other", "runId":"qa-batch"')
        for payload in (duplicate.encode(), b" " * 5000):
            with self.assertRaises(ValueError):
                parse_control(payload)
        for timestamp in ("2026-12-04T13:00:00.1Z", "2026-12-04T13:00:00.123456789Z"):
            self.assertEqual(parse_control(json.dumps(self.control(issuedAtUtc=timestamp)).encode())["issuedAtUtc"], timestamp)

    def test_does_not_emit_for_stale_control_wrong_marker_or_failed_native_probe(self):
        from factory_windows_qa_probe import build_evidence, parse_control

        control = parse_control(json.dumps(self.control()).encode())
        live = self.observation("keep")
        for snapshot, boot, now in ((live, "2026-12-04T12:00:00Z", NOW),
                                    (live, BOOT, "2026-12-04T13:30:00Z"),
                                    ({**live, "boot": {**live["boot"], "nativeVhd": False}}, BOOT, NOW),
                                    ({**live, "marker": {**live["marker"], "contents": "qa-batch/keep-old"}}, BOOT, NOW),
                                    ({**live, "windows": {**live["windows"], "machineName": "bad\nname"}}, BOOT, NOW)):
            with self.assertRaises(ValueError):
                build_evidence(control, snapshot, boot, now)

    def test_file_observations_are_read_only_and_bounded_in_scratch(self):
        from factory_windows_qa_probe import read_observation

        with tempfile.TemporaryDirectory() as scratch:
            path = Path(scratch) / "fixture.txt"
            self.assertEqual(read_observation(path)["contents"], None)
            path.write_bytes(b"original data")
            self.assertEqual(read_observation(path)["contents"], "original data")
            self.assertEqual(path.read_bytes(), b"original data")
            path.write_bytes(b"x" * 5000)
            with self.assertRaises(ValueError):
                read_observation(path)
            with self.assertRaises(ValueError):
                read_observation(Path(scratch))

    def test_cli_requires_opt_in_before_reading_input(self):
        process = subprocess.run([sys.executable, "-B", str(SCRIPT)], input=b"not a control", capture_output=True)
        self.assertEqual(process.returncode, 2)
        self.assertEqual(process.stdout, b"")
        self.assertIn(b"--qa-only", process.stderr)

    def test_cli_flushes_exact_receipt_before_writing_serial_once(self):
        import factory_windows_qa_probe as probe

        data = io.BytesIO()
        control = types.SimpleNamespace(buffer=io.BytesIO(json.dumps(self.control()).encode()))
        output = types.SimpleNamespace(buffer=data)
        reads = []

        class Port:
            def __init__(self, *args, **kwargs):
                self.args, self.kwargs = args, kwargs

            def __enter__(self):
                return self

            def __exit__(self, *_errors):
                pass

            def write(self, line):
                reads.append((self.args, self.kwargs, data.getvalue(), line))
                return len(line)

        with patch.multiple(sys, argv=[str(SCRIPT), "--qa-only"], platform="win32", stdin=control, stdout=output), \
             patch.dict(sys.modules, {"serial": types.SimpleNamespace(Serial=Port)}), \
             patch.object(probe, "observe_windows", return_value=(self.observation("keep"), BOOT)), \
             patch.object(probe, "utc_text", return_value=NOW):
            self.assertEqual(probe.main(), 0)
        self.assertEqual(len(reads), 1)
        args, kwargs, receipt, line = reads[0]
        self.assertEqual((args, kwargs), (("COM1", 115200), {"write_timeout": 2}))
        self.assertEqual(data.getvalue(), receipt)
        self.assertTrue(line.endswith(f"guestSha256={hashlib.sha256(receipt).hexdigest()}\r\n".encode()))

    def test_scratch_symlink_does_not_count_as_a_marker(self):
        from factory_windows_qa_probe import read_observation

        with tempfile.TemporaryDirectory() as scratch:
            target, alias = (Path(scratch) / name for name in ("target", "alias"))
            target.write_bytes(b"marker")
            try:
                os.symlink(target, alias)
            except (OSError, NotImplementedError) as error:
                self.skipTest(f"Cannot create disposable test symlink: {error}")
            with self.assertRaises(ValueError):
                read_observation(alias)
