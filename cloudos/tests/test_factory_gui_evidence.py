import hashlib
import importlib.util
import json
import tempfile
import unittest
from pathlib import Path


SPEC = importlib.util.spec_from_file_location("factory_gui_evidence", Path(__file__).with_name("factory-gui-evidence.py"))
evidence = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(evidence)

GENERATION = "0123456789abcdef" * 4
RECOVERY = "recovery-564d1234-1234-1234-1234-123456789abc.vhdx"


class P3ReceiptTests(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.directory = Path(temp.name)

    def fixture(self, mode, *, sealed=True):
        receipt = {"schemaVersion": 2 if sealed else 1, "event": "boot-handoff-verified",
                   "recordedAt": "2026-12-04T11:00:01Z", "systemId": "win10-ltsc", "mode": mode,
                   "bootNext": "00AB", "verification": "sealed-metadata" if sealed else "offline-chain"}
        if sealed:
            receipt["sealGeneration"] = GENERATION
        if mode == "restore":
            receipt["recovery"] = RECOVERY
        return receipt

    def write_receipt(self, payload, mode):
        name = f"last-{mode}.json"
        (self.directory / name).write_bytes(payload)
        return {"receipts": {mode: {"path": f"/var/lib/cloudos-factory-native/{name}",
                                    "bytes": len(payload), "sha256": hashlib.sha256(payload).hexdigest()}},
                "firmware": {"windowsBoot": "00AB", "description": "Windows Boot Manager"}}

    def read_receipt(self, receipt, mode, *, retained=None, **policy):
        manifest = self.write_receipt(json.dumps(receipt).encode(), mode)
        return evidence.read_p3_receipt(self.directory, manifest, mode, retained, **policy)

    def test_both_formats_preserve_their_original_verification(self):
        click = evidence.instant("2026-12-04T11:00:00Z")
        handoff = (evidence.instant("2026-12-04T11:00:02Z"), "Windows Boot Manager")
        for mode in ("keep", "restore"):
            for sealed in (False, True):
                with self.subTest(mode=mode, sealed=sealed):
                    receipt = self.fixture(mode, sealed=sealed)
                    manifest = self.write_receipt(json.dumps(receipt).encode(), mode)
                    retained = RECOVERY if mode == "restore" else None
                    self.assertEqual(evidence.validate_p3_receipt(self.directory, manifest, mode, click, handoff,
                                                                 retained, (0, 0)), receipt)

    def test_fast_path_requires_sealed_receipts(self):
        self.assertEqual(self.read_receipt(self.fixture("keep"), "keep", require_sealed=True), self.fixture("keep"))
        with self.assertRaisesRegex(ValueError, "sealed-metadata"):
            self.read_receipt(self.fixture("keep", sealed=False), "keep", require_sealed=True)

    def test_rejects_invalid_versions_and_generations(self):
        sealed = self.fixture("keep")
        legacy = self.fixture("keep", sealed=False)
        missing_generation = sealed.copy()
        del missing_generation["sealGeneration"]
        invalid = {
            "missing generation": missing_generation,
            "legacy with generation": dict(legacy, sealGeneration=GENERATION),
            "sealed with legacy verification": dict(sealed, verification="offline-chain"),
            "legacy with sealed verification": dict(legacy, verification="sealed-metadata"),
            "future version": dict(sealed, schemaVersion=3),
            "boolean version": dict(legacy, schemaVersion=True),
            "float version": dict(sealed, schemaVersion=2.0),
        }
        for value in (None, 123, "", GENERATION[:-1], GENERATION + "0", GENERATION.upper(), "g" + GENERATION[1:]):
            invalid[f"generation {value!r}"] = dict(sealed, sealGeneration=value)
        for name, receipt in invalid.items():
            with self.subTest(name=name), self.assertRaises(ValueError):
                self.read_receipt(receipt, "keep")

    def test_sealed_receipts_still_require_provenance_and_mode_specific_fields(self):
        keep = self.fixture("keep")
        restore = self.fixture("restore")
        for mode, receipt in (("keep", dict(keep, recovery=RECOVERY)), ("keep", dict(keep, bootNext="00AC")),
                              ("restore", dict(restore, recovery="../" + RECOVERY)), ("restore", restore)):
            with self.subTest(mode=mode, receipt=receipt), self.assertRaises(ValueError):
                self.read_receipt(receipt, mode, retained="different.vhdx")
        payload = json.dumps(keep).encode()
        manifest = self.write_receipt(payload, "keep")
        (self.directory / "last-keep.json").write_bytes(payload.replace(b"00AB", b"00AC"))
        with self.assertRaisesRegex(ValueError, "digest/size mismatch"):
            evidence.read_p3_receipt(self.directory, manifest, "keep", None)
        manifest = self.write_receipt(payload[:-1] + b', "sealGeneration": "duplicate"}', "keep")
        with self.assertRaisesRegex(ValueError, "Duplicate P3 JSON field"):
            evidence.read_p3_receipt(self.directory, manifest, "keep", None)


if __name__ == "__main__":
    unittest.main()
