import hashlib
import json
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import landist_rc_vmware as rc
from landist_rc_migrate import windows_receipt


class CandidateInstallerTests(unittest.TestCase):
    def test_windows_update_requires_one_complete_post_handoff_receipt(self):
        nonce = "a" * 24
        handoff = f"LANDIST_FINAL_UPDATE_EXIT:{nonce}:0\r\n"
        result = f"LANDIST_WINDOWS:{nonce}:r2:nativeVhd=True:marker=True:explorer=42\r\n"
        self.assertEqual(windows_receipt(handoff + result, nonce), result.rstrip())
        for invalid in (result, result + handoff, handoff + result.rstrip(), handoff + result * 2,
                        handoff + result.replace("nativeVhd=True", "nativeVhd=False")):
            self.assertIsNone(windows_receipt(invalid, nonce))

    def test_update_checks_p3_and_preserves_authenticated_catalog(self):
        script = rc.installer("run", "1" * 64, rc.TARGET_P3_UUID, "partition", "dmi", rc.PACKAGE).decode()
        self.assertIn("mount -t ext4 -o ro,noload /dev/sda3", script)
        self.assertNotIn("/dev/sda1", script)
        self.assertNotIn("/dev/sda4", script)
        self.assertNotIn("baseline-init", script)
        self.assertNotIn("baseline-migrate", script)
        self.assertLess(script.index("blkid -s UUID"), script.index("mount -t ext4 -o rw,"))
        self.assertLess(script.index("baseline-catalog.key > /prior-catalog"), script.index("mount -t ext4 -o rw,"))
        self.assertLess(script.index('tar --numeric-owner -xzf /lan-rc.tar.gz "$path"'), script.index("sha256sum -c /prior-catalog"))
        self.assertNotIn("--no-overwrite-dir", script)

    def test_targeted_candidate_checks_scope_and_pin(self):
        with tempfile.TemporaryDirectory() as sandbox:
            package = Path(sandbox)
            payload = b"mock archive"
            (package / "p3-update.tar.gz").write_bytes(payload)
            manifest = {"type": "product", "systemId": "win10-ltsc", "qaProbe": None,
                        "installScope": "p3-only", "rootFilesystemUuid": rc.TARGET_P3_UUID,
                        "inputs": {"etc/tci/factory-native.json": "1" * 64}}
            (package / "manifest.json").write_text(json.dumps(manifest), encoding="ascii")
            digest = hashlib.sha256(payload).hexdigest()
            with patch.object(rc.subprocess, "run", return_value=subprocess.CompletedProcess([], 0, "", "")) as verifier:
                verified, _, _ = rc.candidate_snapshot(package, digest, True)
                self.assertEqual(verified, payload)
                self.assertEqual(verifier.call_args.args[0][-2:], ["--expected-p3-uuid", rc.TARGET_P3_UUID])
                with self.assertRaisesRegex(ValueError, "Unexpected RC archive"):
                    rc.candidate_snapshot(package, "f" * 64, True)
                manifest["installScope"] = "p3-and-esp"
                (package / "manifest.json").write_text(json.dumps(manifest), encoding="ascii")
                with self.assertRaisesRegex(ValueError, "exact observed P3 binding"):
                    rc.candidate_snapshot(package, digest, True)


if __name__ == "__main__":
    unittest.main()
