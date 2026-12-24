import hashlib
from pathlib import Path
import tempfile
import unittest

from direct_efi_evidence import measure_key


class DirectEFITest(unittest.TestCase):
    def test_only_reviewed_frame_after_enter_counts(self):
        with tempfile.TemporaryDirectory() as scratch:
            folder = Path(scratch)
            menu = '0' * 32 + '.png'
            logo = '1' * 32 + '.png'
            (folder / menu).write_bytes(b'menu')
            (folder / logo).write_bytes(b'logo')
            reviewed = hashlib.sha256(b'logo').hexdigest()
            key = dict(method='COM2 Enter', before=100, after=200, utc=100)
            frame = dict(seq=1, ns=5000000100, utc=5000000100, stamp=200, file=logo)
            frames = [dict(seq=0, ns=20, utc=20, stamp=10, file=menu), frame]
            result = dict(key=key, logo=dict(**frame, score=.98), errors=[], frames=2)
            self.assertEqual(measure_key(result, frames, folder, reviewed), 5000)
            for invalid in [dict(clipped=True), dict(errors=['lost']), dict(logo=None), dict(frames=1),
                            dict(key={**key, 'method': 'mouse'}), dict(key={**key, 'before': 10})]:
                with self.assertRaises(ValueError):
                    measure_key({**result, **invalid}, frames, folder, reviewed)
            with self.assertRaises(ValueError):
                measure_key(result, frames, folder, '0' * 64)
