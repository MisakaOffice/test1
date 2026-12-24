from pathlib import Path
from tempfile import TemporaryDirectory
import unittest

from debian.reboot_seed import create_seed


class DebianSeedTests(unittest.TestCase):
    def test_seed_retains_graphics_and_changes_only_qa_shutdown(self):
        with TemporaryDirectory() as temp:
            output = Path(temp) / 'seed'
            create_seed(output)
            probe = (output / 'probe').read_bytes()
            unit = (output / 'proof.service').read_bytes()
            self.assertIn(b'MARKER_PRIOR=', probe)
            self.assertLess(probe.index(b'GRAPHICAL_SESSION_OK'), probe.index(b'systemd-run --unit=qa-guest-reboot'))
            self.assertNotIn(b'systemctl --no-block poweroff', probe)
            self.assertIn(b'exec >>/dev/ttyS0 2>&1', probe)
            self.assertIn(b'Type=simple\nStandardInput=null\nStandardOutput=journal', unit)
            self.assertNotIn(b'TTYPath=', unit)
            with self.assertRaises(FileExistsError):
                create_seed(output)
            self.assertEqual((output / 'probe').read_bytes(), probe)
