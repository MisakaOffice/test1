import hashlib
import json
from pathlib import Path
import re
import subprocess
import tempfile
import unittest
import uuid

import offline_fsck as audit


class OfflineChecks(unittest.TestCase):
    def test_all_drives_read_only(self):
        options = audit.drive(Path('disk.raw'), 'pool')
        block = json.loads(options[1])
        self.assertTrue(block['read-only'])
        self.assertTrue(block['file']['read-only'])
        self.assertEqual(block['driver'], 'raw')

    def test_active_lock_refused_before_disk_access(self):
        with tempfile.TemporaryDirectory() as directory:
            trial = Path(directory)
            (trial / 'linux-qa.vmx.lck').mkdir()
            with self.assertRaisesRegex(ValueError, 'lock'):
                audit.inputs(trial)

    def test_deny_writers_both_directions(self):
        with tempfile.TemporaryDirectory() as directory:
            disk = Path(directory) / 'synthetic.raw'
            disk.write_bytes(b'fixture')
            with disk.open('r+b'), self.assertRaises(OSError), audit.deny_writers(disk):
                self.fail('existing writer admitted')
            with audit.deny_writers(disk):
                self.assertEqual(disk.read_bytes(), b'fixture')
                with self.assertRaises(OSError), disk.open('r+b'):
                    self.fail('concurrent writer admitted')

    def test_real_e2fsck_clean_dirty_and_corrupt(self):
        with tempfile.TemporaryDirectory(dir=audit.DESKTOP) as scratch:
            work = Path(scratch)
            for case in ['clean', 'dirty-root', 'corrupt-pool', 'missing-root']:
                with self.subTest(case=case):
                    trial = work / case
                    trial.mkdir()
                    ids = {key: str(uuid.uuid4()) for key in ['part', 'fs']}
                    (trial / 'ids.json').write_text(json.dumps(ids))
                    disk = trial / 'disk.raw'
                    with disk.open('xb') as stream:
                        stream.truncate(96 << 20)
                    maker = (Path(__file__).with_name('make_fsck_fixture.sh')).read_bytes()
                    maker = maker.replace(b'@PART@', ids['part'].encode()).replace(b'@FS@', ids['fs'].encode()).replace(b'@CASE@', case.encode())
                    command = audit.guest(work, audit.DEFAULT_QEMU, audit.DESKTOP, maker,
                                          ['-drive', f'file={disk},if=virtio,format=raw'])
                    result = subprocess.run(command, capture_output=True, timeout=180, check=True)
                    self.assertIn(b'FIXTURE_CREATED', result.stdout)
                    with disk.open('rb') as stream:
                        before = hashlib.file_digest(stream, 'sha256').digest()
                    result = audit.check(trial, work, audit.DEFAULT_QEMU, audit.DESKTOP, 180)
                    with disk.open('rb') as stream:
                        self.assertEqual(before, hashlib.file_digest(stream, 'sha256').digest())
                    self.assertEqual(result.returncode == 0, case == 'clean', result.stdout[-2400:])
                    if case == 'clean':
                        self.assertEqual(result.stdout.count(b'FSCK_CLEAN path='), 4)
                        self.assertIn(b'/v1/root.ext4', result.stdout)
                    else:
                        self.assertNotIn(b'QA_FSCK_COMPLETE', result.stdout)
                        if case == 'corrupt-pool':
                            match = re.search(rb'FSCK_ERROR path=pool .*e2fsck_exit=(\d+)', result.stdout)
                            self.assertIsNotNone(match, result.stdout)
                            self.assertTrue(int(match[1]) & 4, result.stdout)
                        else:
                            self.assertIn({'dirty-root': b'state=not clean', 'missing-root': b'missing required root'}[case], result.stdout)


if __name__ == '__main__':
    unittest.main()
