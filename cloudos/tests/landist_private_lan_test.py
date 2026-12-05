import json
import tempfile
import unittest
from pathlib import Path

from landist_private_lan import PREFIX, initrd_overlay, read_evidence, verify_backing, vmx_text


class PrivateLanTests(unittest.TestCase):
    def test_vmx_only_connects_to_the_attempt_segment(self):
        segment = "50 a0 18 76 ac 2b 4a 48-bc 27 50 57 ca 5f 4b cb"
        settings = dict(line.split(" = ", 1) for line in vmx_text("receiver", segment).splitlines())
        self.assertEqual(settings['ethernet0.connectionType'], '"pvn"')
        self.assertEqual(settings['ethernet0.pvnID'], f'"{segment}"')
        self.assertEqual(settings['ide1:0.deviceType'], '"cdrom-image"')
        self.assertEqual(settings['sharedFolder.maxNum'], '"0"')
        self.assertEqual([key for key in settings if key.startswith("ethernet") and key.endswith(".present")],
                         ["ethernet0.present"])
        self.assertFalse(any(key.endswith(".vnet") or str(value).endswith('.vmdk"')
                             for key, value in settings.items()))
        for unsafe in ["VMnet0", 'x"\nethernet0.connectionType = "bridged', ""]:
            with self.assertRaises(RuntimeError):
                vmx_text("receiver", unsafe)

    def test_evidence_rejects_stale_nonce_and_partial_lines(self):
        with tempfile.TemporaryDirectory() as root:
            path = Path(root) / "serial.log"
            wanted = {"nonce": "fresh", "event": "ready"}
            path.write_bytes((PREFIX + json.dumps({**wanted, "nonce": "old"}) + "\n" +
                              PREFIX + json.dumps(wanted)).encode())
            self.assertEqual(read_evidence(path, "fresh"), [])
            with path.open("ab") as stream:
                stream.write(b"\r\n")
            self.assertEqual(read_evidence(path, "fresh"), [wanted])

    def test_overlay_uses_fixed_local_names_and_newc(self):
        archive = initrd_overlay(b"\x7fELF probe", b"#!/bin/busybox sh\n")
        self.assertTrue(archive.startswith(b"070701"))
        self.assertIn(b"pvn-probe\0", archive)
        self.assertIn(b"pvn-init\0", archive)
        self.assertIn(b"TRAILER!!!\0", archive)
        self.assertEqual(len(archive) % 4, 0)

    def test_backing_rejects_missing_segment_or_disconnected_nic(self):
        with tempfile.TemporaryDirectory() as root:
            path = Path(root) / "vmware.log"
            segment = "50 a0 18 76 ac 2b 4a 48-bc 27 50 57 ca 5f 4b cb"
            log = f'ethernet0.connectionType = "pvn"\nethernet0.pvnID = "{segment}"\n'
            log += "MACVNetConnectToNetwork 'Ethernet0' notify available\n"
            path.write_text(log)
            verify_backing(path, segment)
            with self.assertRaises(RuntimeError):
                verify_backing(path, "wrong segment")
            path.write_text(log + "[msg.device.startdisconnected]")
            with self.assertRaises(RuntimeError):
                verify_backing(path, segment)


if __name__ == "__main__":
    unittest.main()
