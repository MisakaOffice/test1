import unittest
from pathlib import Path
from tempfile import TemporaryDirectory
from types import SimpleNamespace
from unittest.mock import Mock, patch

from landist_private_sender import (DIGEST, SEGMENT, SIZE, GuestReadBudget, check_volume_budgets, flat_vmdk,
                                    parse_volume_budgets, sender_init, sender_vmx, verify_preview_console,
                                    verify_receiver_pvn)


class SealedSenderTests(unittest.TestCase):
    def test_extent_is_read_only_and_only_points_at_the_base(self):
        extent = flat_vmdk(Path("E:/CloudOS-Landist-QA/sealed-reference/base.vhdx"))
        self.assertIn(f'RDONLY {SIZE // 512} FLAT "E:\\CloudOS-Landist-QA\\sealed-reference\\base.vhdx" 0', extent)
        self.assertNotIn("\nRW ", extent)
        with self.assertRaises(RuntimeError):
            flat_vmdk(Path("E:/CloudOS-Landist-QA/sealed-reference/base.vhdx.partial"))
        with self.assertRaises(RuntimeError):
            flat_vmdk(Path("E:/unrelated/base.vhdx"))

    def test_new_sender_is_confined_to_reserved_pvn_and_pinned_receiver(self):
        config = sender_vmx()
        self.assertIn('ethernet0.connectionType = "pvn"', config)
        self.assertIn(f'ethernet0.pvnID = "{SEGMENT}"', config)
        self.assertIn('scsi0:0.fileName = "source.vmdk"', config)
        self.assertNotIn('ethernet1.present', config)
        pin = "1" * 64
        script = sender_init("a" * 32, pin).decode()
        self.assertIn("blockdev --setro /dev/sda", script)
        self.assertIn(DIGEST, script)
        self.assertIn(f"-receiver 198.18.42.12 -receiver-pin {pin}", script)
        with self.assertRaises(RuntimeError):
            sender_init("a" * 32, "0" * 64)

    def test_readonly_qualification_has_no_ip_configuration_or_send(self):
        script = sender_init("a" * 32, None).decode()
        self.assertIn("blockdev --setro /dev/sda", script)
        for flag in ("-readonly-block-v0", "-verify-source-only", "-verify-timeout 15m"):
            self.assertIn(flag, script)
        self.assertNotIn("ip addr add", script)
        self.assertNotIn("-receiver-pin", script)
        self.assertNotIn('ethernet0.present = "TRUE"', sender_vmx(network=False))

    def test_preview_shell_invokes_the_nonserving_sender_path(self):
        pin = "2" * 64
        script = sender_init("a" * 32, pin, preview=True).decode()
        self.assertIn(f"-receiver 198.18.42.12 -receiver-pin {pin} -preview-only -timeout 22m", script)
        with self.assertRaises(RuntimeError):
            sender_init("a" * 32, None, preview=True)

    def test_network_clock_uses_trusted_launcher_utc_before_tls(self):
        epoch = 1_796_422_600
        script = sender_init("a" * 32, "f" * 64, preview=True, utc_epoch=epoch).decode()
        self.assertLess(script.index(f"date -u -s @{epoch}"), script.index("-preview-only"))
        self.assertIn(f'test "$now" -ge {epoch}', script)
        with self.assertRaisesRegex(RuntimeError, "trusted host UTC"):
            sender_init("a" * 32, "f" * 64, utc_epoch="not a timestamp")

    def test_split_budget_checks_each_volume_and_counts_sender_reserve(self):
        floor = 10 << 30
        first = SIZE // 2
        budgets = parse_volume_budgets([f"C:/,{first},{floor}", f"E:/,{SIZE-first},{floor}"])
        free = {"C": first + floor, "E": SIZE - first + (20 << 30) + (512 << 20)}
        usage = Mock(side_effect=lambda root: SimpleNamespace(free=free[str(root)[0]]))
        check_volume_budgets(budgets, "C", usage=usage, before_boot=True)
        free["C"] -= 1
        free["E"] += 1 << 30
        with self.assertRaisesRegex(RuntimeError, "C:"):
            check_volume_budgets(budgets, "C", usage=usage, before_boot=True)
        check_volume_budgets(budgets, "C", usage=usage, during_run=True)
        free["C"] = first + floor
        free["E"] = SIZE - first + floor + (512 << 20) - 1
        with self.assertRaisesRegex(RuntimeError, "E:"):
            check_volume_budgets(budgets, "C", usage=usage, before_boot=True)
        check_volume_budgets(budgets, "C", usage=usage)

    def test_budget_rejects_duplicate_volume_undeclared_receiver_and_incomplete_growth(self):
        floor = 10 << 30
        for entries in ([f"C:/,{SIZE},{floor}", f"c:/,1,{floor}"], [f"C:/,{SIZE-1},{floor}"],
                        [f"C:/,{SIZE},1"], [f"C:/redirected,{SIZE},{floor}"]):
            with self.subTest(entries=entries), self.assertRaises(RuntimeError):
                parse_volume_budgets(entries)
        with self.assertRaisesRegex(RuntimeError, "VMX volume"):
            check_volume_budgets(parse_volume_budgets([f"E:/,{SIZE},{floor}"]), "C")

    def test_receiver_requires_exactly_one_private_nic(self):
        verify_receiver_pvn(sender_vmx())
        for text in (sender_vmx().replace(SEGMENT, "wrong"),
                     sender_vmx().replace('"pvn"', '"bridged"'),
                     sender_vmx() + '\nethernet1.present = "TRUE"',
                     sender_vmx() + '\nethernet0.connectionType = "pvn"',
                     sender_vmx() + '\nethernet0.vnet = "VMnet8"'):
            with self.subTest(text=text), self.assertRaises(RuntimeError):
                verify_receiver_pvn(text)

    @patch("landist_private_sender.progress")
    def test_preview_console_uses_only_the_last_receiver_pin(self, progress):
        old_pin, new_pin = "1" * 64, "2" * 64
        with TemporaryDirectory() as folder:
            vmx = Path(folder).resolve() / "receiver.vmx"
            text = 'serial0.fileName = "receive.log"\n'
            with vmx.with_name("receive.log").open("w", encoding="ascii") as serial:
                serial.write(f"QA_PVN_RECEIVER_PIN={old_pin}\nQA_PVN_RECEIVER_PIN={new_pin}\n")
            verify_preview_console(vmx, text, new_pin)
            progress.assert_called_once()
            with self.assertRaisesRegex(RuntimeError, "expected preview pin"):
                verify_preview_console(vmx, text, old_pin)
            with self.assertRaisesRegex(RuntimeError, "dedicated receiver serial console"):
                verify_preview_console(vmx, text.replace("receive.log", "../receive.log"), new_pin)

    @patch("landist_private_sender.progress")
    def test_slow_read_budget_tracks_bytes_not_repeated_lines(self, progress):
        reads = GuestReadBudget()
        reads.observe(f'{{"phase":"guest-index","bytesRead":0,"totalBytes":{SIZE}}}'.encode(), 10)
        reads.check(200)
        progress.assert_called_once()
        reads.observe(f'{{"phase":"guest-index","bytesRead":0,"totalBytes":{SIZE}}}'.encode(), 220)
        with self.assertRaisesRegex(RuntimeError, "did not advance"):
            reads.check(310)
        reads.observe(f'{{"phase":"guest-index","bytesRead":42,"totalBytes":{SIZE}}}'.encode(), 310)
        reads.check(311)
        reads.observe(b'{"phase":"pairing"}', 320)
        reads.check(2000)


if __name__ == "__main__":
    unittest.main()
