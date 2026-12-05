import tempfile
import time
import unittest
from pathlib import Path
from unittest.mock import patch

import landist_windows_smoke as smoke


class OfflineWindowsSmokeTests(unittest.TestCase):
    def test_vm_has_only_disposable_relative_inputs(self):
        settings = dict(line.split(" = ", 1) for line in smoke.windows_vmx().splitlines())
        self.assertEqual(settings["sata0:0.fileName"], '"ltsc.vmdk"')
        self.assertEqual(settings["sata0:0.mode"], '"independent-nonpersistent"')
        self.assertEqual(settings["nvram"], '"boot.nvram"')
        self.assertEqual(settings["serial0.fileName"], '"serial.log"')
        for key in ("ethernet0", "usb", "vmci0", "floppy0"):
            self.assertEqual(settings[key + ".present"], '"FALSE"')
        self.assertNotIn("sata0:1.present", settings)

    def test_stock_serial_is_not_upgraded_to_native_boot_evidence(self):
        manual = (b"GUI-NATIVE-20261204-1820 phase=manual result=SKIP shutdown=NONE windows=EnterpriseS "
                  b"21H2 build=19044.1288 ui=zh-CN computer=CL-LTSC-1820")
        with tempfile.TemporaryDirectory() as temp:
            folder = Path(temp)
            (folder / "serial.log").write_bytes(b"stale prefix " + manual + b"\r\n" + manual + b"\r\n")
            with patch.object(smoke, "FREE_FLOOR", 0):
                observed = smoke.observe(folder, time.monotonic())
        self.assertEqual(observed, manual.decode("ascii"))
        self.assertNotIn("nativeVhd=true", observed)

    def test_truncated_input_is_not_a_valid_gpt(self):
        with tempfile.TemporaryFile() as file:
            file.write(b"KDMV" + b"\0" * 508)
            file.seek(0)
            with self.assertRaisesRegex(ValueError, "Unsupported sparse header"):
                smoke.bound_gpt(file)


if __name__ == "__main__":
    unittest.main()
