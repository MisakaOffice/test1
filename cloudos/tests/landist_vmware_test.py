import os
import subprocess
import sys
import tempfile
import threading
import unittest
from pathlib import Path

from landist_vmware import (
    MARKER_PREFIX, boot_floppy, run_command, running_vms, vmx_text, wait_serial,
)


class VMwareHarnessTests(unittest.TestCase):
    def test_command_timeout_terminates_child(self):
        with self.assertRaises(subprocess.TimeoutExpired):
            run_command([sys.executable, "-c", "import time; time.sleep(30)"], 0.2)

    def test_running_list_requires_matching_count_and_absolute_vmx(self):
        disk = Path.cwd() / "isolated.vmx"
        self.assertEqual(running_vms(f"Total running VMs: 1\n{disk}\n"), {os.path.normcase(str(disk))})
        for invalid in ("error: no connection", "Total running VMs: 1\n", "Total running VMs: 1\nrelative.vmx\n",
                        f"Total running VMs: 2\n{disk}\n{disk}\n"):
            with self.subTest(invalid=invalid), self.assertRaises(ValueError):
                running_vms(invalid)

    def test_boot_media_and_vmx_are_disposable(self):
        image = boot_floppy("9" * 32)
        self.assertEqual(len(image), 1440 * 1024)
        self.assertEqual(image[510:512], b"\x55\xaa")
        self.assertEqual(image.count((MARKER_PREFIX + "9" * 32 + "\r\n").encode()), 1)
        settings = vmx_text()
        for value in ('ethernet0.present = "FALSE"', 'sharedFolder.maxNum = "0"', 'usb.present = "FALSE"',
                      'serial0.fileName = "serial.log"', 'floppy0.fileName = "probe.flp"', 'memsize = "128"'):
            self.assertIn(value, settings)
        self.assertNotIn(".vmdk", settings)

    def test_serial_requires_complete_exact_fresh_line(self):
        with tempfile.TemporaryDirectory() as folder:
            serial = Path(folder) / "serial.log"
            nonce = "9" * 32
            serial.write_bytes((f"{MARKER_PREFIX}{'8' * 32}\r\nextra {MARKER_PREFIX}{nonce}\r\n"
                                f"{MARKER_PREFIX}{nonce}").encode())
            with self.assertRaises(TimeoutError):
                wait_serial(serial, nonce, 0.1)
            timer = threading.Timer(0.1, lambda: serial.write_bytes((MARKER_PREFIX + nonce + "\r\n").encode()))
            timer.start()
            try:
                self.assertEqual(wait_serial(serial, nonce, 1), MARKER_PREFIX + nonce)
            finally:
                timer.join()

    def test_serial_capture_is_capped(self):
        with tempfile.TemporaryDirectory() as folder:
            serial = Path(folder) / "serial.log"
            serial.write_bytes(b"a" * (64 * 1024 + 1))
            with self.assertRaises(ValueError):
                wait_serial(serial, "9" * 32, 1)


if __name__ == "__main__":
    unittest.main()
