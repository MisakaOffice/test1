import unittest
from pathlib import Path

import maint_vmware as smoke


class MaintenanceVmwareTest(unittest.TestCase):
    def test_live_config_has_no_passthrough_or_network_and_only_private_disk(self):
        config = smoke.live_config(Path('D:/qa/rc09.iso'), 'maint-test', True)
        self.assertIn('firmware = "efi"', config)
        self.assertIn('bios.bootOrder = "cdrom,hdd"', config)
        self.assertIn('ethernet0.present = "FALSE"', config)
        self.assertIn('usb.present = "FALSE"', config)
        self.assertIn('sharedFolder.maxNum = "0"', config)
        self.assertIn('scsi0:0.fileName = "target.vmdk"', config)
        self.assertIn('sata0:0.fileName = "D:/qa/rc09.iso"', config)

    def test_guest_os_matches_chain_loaded_windows(self):
        self.assertIn('guestOS = "windows9-64"', smoke.live_config(None, 'maint-test', True))
        self.assertIn('guestOS = "debian12-64"', smoke.live_config(None, 'maint-test', True, guest_os='debian12-64'))
        with self.assertRaises(ValueError):
            smoke.live_config(None, 'maint-test', True, guest_os='other')

    def test_installed_config_does_not_leave_boot_media_connected(self):
        config = smoke.live_config(None, 'maint-test', True)
        self.assertIn('bios.bootOrder = "hdd"', config)
        self.assertNotIn('sata0', config)
        self.assertIn('scsi0:0.fileName = "target.vmdk"', config)

    def test_optional_vnc_console_is_loopback_only(self):
        self.assertNotIn('RemoteDisplay', smoke.live_config(None, 'maint-test', True))
        config = smoke.live_config(None, 'maint-test', True, vnc_port=5931)
        self.assertIn('RemoteDisplay.vnc.ip = "127.0.0.1"', config)
        self.assertIn('RemoteDisplay.vnc.port = "5931"', config)
        with self.assertRaises(ValueError):
            smoke.live_config(None, 'maint-test', True, vnc_port=80)

    def test_running_inventory_must_be_well_formed(self):
        self.assertEqual(smoke.inventory('Total running VMs: 1\nD:\\VMs\\existing.vmx\n'),
                         {Path('D:/VMs/existing.vmx')})
        with self.assertRaises(ValueError):
            smoke.inventory('Total running VMs: 2\nD:\\VMs\\existing.vmx\n')

    def test_safety_stops_before_the_eight_gib_floor(self):
        self.assertIsNone(smoke.space_problem(16 << 30, 2 << 30))
        self.assertIsNotNone(smoke.space_problem(12 << 30, 0))
        self.assertIsNotNone(smoke.space_problem(20 << 30, 6 << 30))

    def test_acknowledged_write_hold_ignores_stop_deadline_and_space_guard(self):
        self.assertEqual(smoke.observation_action(protected=True, finished=False, boot_disk=True,
                                                  stop=True, problem='low space', expired=True), 'wait')

    def test_disk_boot_requires_finished_write_and_explicit_request(self):
        self.assertEqual(smoke.observation_action(protected=True, finished=True, boot_disk=True,
                                                  stop=False, problem=None, expired=True), 'disk-boot')
        self.assertEqual(smoke.observation_action(protected=False, finished=False, boot_disk=True,
                                                  stop=False, problem=None, expired=True), 'stop')

    def test_disk_boot_preserves_vm_identity_and_detaches_cdrom(self):
        config = smoke.live_config(Path('D:/qa/rc09b.iso'), 'maint-test', True)
        installed = smoke.disk_boot_config(config + 'uuid.bios = "device UUID"\nnvram = "nvram"\n')
        self.assertIn('uuid.bios = "device UUID"', installed)
        self.assertIn('nvram = "nvram"', installed)
        self.assertIn('scsi0:0.fileName = "target.vmdk"', installed)
        self.assertIn('bios.bootOrder = "hdd"', installed)
        self.assertNotIn('sata0', installed)

    def test_sata_disk_uses_a_controller_separate_from_the_cdrom(self):
        config = smoke.live_config(Path('D:/qa/rc09b.iso'), 'maint-test', True, 'sata')
        installed = smoke.disk_boot_config(config)
        self.assertIn('sata0:0.deviceType = "cdrom-image"', config)
        self.assertIn('sata1:0.fileName = "target.vmdk"', installed)
        self.assertNotIn('sata0', installed)
        self.assertIn('serial0.fileName = "serial-disk.log"', installed)
        self.assertNotIn('serial0.fileName = "serial.log"', installed)


if __name__ == '__main__':
    unittest.main()
