import hashlib
import io
import tempfile
import types
import unittest
from pathlib import Path
from unittest.mock import patch

import landist_windows_loopback as loopback


class DenseReplayTest(unittest.TestCase):
    def test_settle_is_independently_pinned_and_namespaced(self):
        nonce = "a" * 24
        self.assertEqual(loopback.paths(nonce, "settle")[0].name, f"native-settle-{nonce}")
        self.assertNotEqual(loopback.report_path(nonce, "settle"), loopback.report_path(nonce, True))
        self.assertEqual(loopback.package_pin("settle")[1], "23b6d241abd67e06afffef1958809ff2f631515a7f7128e6603616f023007ec2")

    def test_checkpoint_reserves_the_copy_as_well_as_publish_growth(self):
        folder = Path("C:/CloudOS-Landist-QA/native-settle-unit")
        disk_bytes = 1000
        nvram_bytes = 270840
        previous_gate = loopback.FREE_FLOOR + loopback.DISK_CAP - disk_bytes + (2 << 30)
        with patch.object(loopback.shutil, "disk_usage", return_value=types.SimpleNamespace(free=previous_gate)):
            loopback.require_publish_space(folder, disk_bytes)
            with self.assertRaisesRegex(ValueError, "checkpoint"):
                loopback.require_publish_space(folder, disk_bytes, disk_bytes + nvram_bytes)
        with patch.object(loopback.shutil, "disk_usage", return_value=types.SimpleNamespace(free=previous_gate + disk_bytes + nvram_bytes)):
            loopback.require_publish_space(folder, disk_bytes, disk_bytes + nvram_bytes)

    def test_split_budget_keeps_floors_independent(self):
        working = loopback.ROOT
        auxiliary = loopback.SETTLE_AUX_ROOT
        working_min = loopback.FREE_FLOOR + loopback.DISK_CAP + loopback.SETTLE_C_OVERHEAD
        auxiliary_min = loopback.SETTLE_AUX_FLOOR + loopback.DISK_CAP + loopback.NVRAM_BYTES + loopback.AUX_BYTES
        available = {working: working_min, auxiliary: auxiliary_min}
        with patch.object(loopback.shutil, "disk_usage", side_effect=lambda path: types.SimpleNamespace(free=available[path])):
            loopback.require_split_space(working, auxiliary)
            available[working] -= 1
            available[auxiliary] += 1000
            with self.assertRaisesRegex(ValueError, str(working_min)):
                loopback.require_split_space(working, auxiliary)
            available[working] += 1000
            available[auxiliary] = auxiliary_min - 1
            with self.assertRaisesRegex(ValueError, str(auxiliary_min)):
                loopback.require_split_space(working, auxiliary)

    def test_checkpoint_copy_is_exact_and_cannot_replace_evidence(self):
        data = b"retained draft\0"
        with tempfile.TemporaryDirectory() as directory:
            folder = Path(directory)
            copy = folder / "rc1-child.vmdk"
            self.assertEqual(loopback.copy_checkpoint_file(io.BytesIO(data), copy, len(data)), hashlib.sha256(data).hexdigest())
            with self.assertRaises(FileExistsError):
                loopback.copy_checkpoint_file(io.BytesIO(b"changed"), copy, 7)
            self.assertEqual(copy.read_bytes(), data)
            with self.assertRaisesRegex(ValueError, "grew"):
                loopback.copy_checkpoint_file(io.BytesIO(data), folder / "long.vmdk", len(data) - 1)
            with self.assertRaisesRegex(ValueError, "Truncated"):
                loopback.copy_checkpoint_file(io.BytesIO(data), folder / "short.vmdk", len(data) + 1)

    def test_guest_poweroff_must_precede_automation_teardown(self):
        header = "Log for VMware Workstation pid=4123 version=17\n"
        guest = "Chipset: The guest has requested that the virtual machine be powered off.\n"
        teardown = "VMAutomationPowerOff: Powering off.\n"
        end = 'ConfigDB: Setting cleanShutdown = "TRUE"\nVMX exit (0).\n'
        self.assertTrue(loopback.guest_poweroff(header + guest + teardown + end, 4123))
        for log in (header + teardown + guest + end, header + teardown + end, header + guest, guest + end):
            self.assertFalse(loopback.guest_poweroff(log, 4123))
        self.assertFalse(loopback.guest_poweroff(header + guest + end, 9876))

    def test_replay_namespace_does_not_reuse_historical_evidence(self):
        nonce = "a" * 24
        self.assertEqual(loopback.paths(nonce, dense=True)[0].name, f"native-dense-{nonce}")
        self.assertNotEqual(loopback.report_path(nonce, dense=True), loopback.report_path(nonce))

    def test_r3_requires_the_new_r2_marker(self):
        nonce = "a" * 24
        prior = "b" * 24
        start = f"LANDIST_FINAL_UPDATE_EXIT:{nonce}:0\n"
        mark = f"LANDIST_WINDOWS:{nonce}:r3:nativeVhd=True:marker=True:explorer=123:inherited={prior}"
        self.assertEqual(loopback.windows_receipt(start + mark, nonce, 3, prior), mark)
        self.assertIsNone(loopback.windows_receipt(start + mark, nonce, 3))
        self.assertIsNone(loopback.windows_receipt(mark + "\n" + start, nonce, 3, prior))

    def test_outer_ntfs_rejects_sparse_flags_and_unallocated_runs_independently(self):
        def record(file_flags, data_flags, run):
            header = types.SimpleNamespace(flags=data_flags, resident=False, name="")
            attributes = types.SimpleNamespace(STANDARD_INFORMATION=types.SimpleNamespace(file_attributes=file_flags),
                                               DATA=[types.SimpleNamespace(header=header)])
            return types.SimpleNamespace(attributes=attributes, dataruns=lambda: [run], size=lambda: 4096)

        expected = {"fileFlagsHex": "0x0020", "unnamedDataFlagsHex": "0x0000", "logicalBytes": 4096, "runlistHolesBytes": 0}
        self.assertEqual(loopback.dense_allocation(record(0x20, 0, (12, 1)), 4096, "version-2.vhdx"), expected)
        for file_flags, data_flags, run in ((0x220, 0, (12, 1)), (0x20, 0x8000, (12, 1)),
                                            (0x20, 0, (None, 1)), (0x20, 0, (12, 0))):
            with self.subTest(file_flags=file_flags, data_flags=data_flags, run=run), self.assertRaises(ValueError):
                loopback.dense_allocation(record(file_flags, data_flags, run), 4096, "version-2.vhdx")
