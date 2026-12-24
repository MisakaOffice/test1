import unittest
import os
import queue
from pathlib import Path
import struct
import subprocess
import tempfile
from unittest.mock import Mock

import grid_click as grid
from grid_click import click_events, verify_guest, clean_return


class GridEvidence(unittest.TestCase):
    def test_changed_return_frame_is_not_accepted(self):
        with tempfile.TemporaryDirectory() as tmp:
            monitor = Mock(deadline=10**12); monitor.frame.side_effect = [('first',640,480),('changed',640,480),('changed',640,480)]
            answers = queue.Queue(); answers.put('first'); answers.put('abort')
            with self.assertRaisesRegex(ValueError, 'aborted'):
                grid.reviewed_click(monitor, answers, Path(tmp), 'return', 'test', review_only=True)
            monitor.send.assert_not_called()
    @unittest.skipUnless(os.name == 'nt', 'Windows file-sharing protection')
    def test_offline_lease_refuses_writers_and_cannot_be_replaced(self):
        with tempfile.TemporaryDirectory() as tmp:
            disk = Path(tmp)/'installed.raw'; disk.write_bytes(b'private fixture')
            with disk.open('r+b'), self.assertRaises(OSError):
                with grid.offline_lease(disk): self.fail('accepted a writable parent')
            with grid.offline_lease(disk):
                self.assertEqual(disk.read_bytes(), b'private fixture')
                with self.assertRaises(OSError): disk.open('r+b').close()
                with self.assertRaises(OSError): disk.unlink()

    @unittest.skipUnless(os.name == 'nt' and (grid.TOOLS/'qemu-2025/qemu-img.exe').is_file(), 'requires staged qemu-img only')
    def test_real_standalone_formats_accept_a_new_child_under_lease(self):
        binary = grid.TOOLS/'qemu-2025/qemu-img.exe'
        with tempfile.TemporaryDirectory() as tmp:
            for fmt in ('qcow2','vmdk'):
                disk = Path(tmp)/f'installed.{fmt}'; child = Path(tmp)/f'{fmt}-child.qcow2'
                def image(*args): return subprocess.check_output([binary,*args],timeout=10)
                image('create','-f',fmt,disk,'4M'); original = disk.read_bytes()
                with grid.offline_lease(disk):
                    grid.validate_parent(disk,fmt)
                    image('create','-f','qcow2','-F',fmt,'-b',disk,child)
                    image('compare','-f',fmt,'-F','qcow2',disk,child)
                self.assertEqual(original,disk.read_bytes())
    def test_explicit_storage_and_guest_keys(self):
        base = ['fixture','trial','a'*32,'aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee','--slot','v0','--mode','restore','--distro','ubuntu']
        defaults = grid.parser().parse_args(base)
        self.assertEqual((defaults.transport, defaults.format, defaults.usb, defaults.return_keys), ('nvme','raw',False,'cad'))
        for transport in ('nvme','sata'):
            args = grid.parser().parse_args(base + ['--format','qcow2','--transport',transport,'--usb','--return-keys','vt-cad'])
            devices = grid.storage_args(args.transport, Path('child.qcow2'), Path('usb.raw'))
            self.assertIn('ide-hd,drive=os,bus=ide.0' if transport == 'sata' else 'nvme,drive=os,serial=GRIDQATEST', devices)
            self.assertIn('if=none,id=media,format=raw,readonly=on,file=usb.raw', devices)
        for policy, expected in [('cad',[['ctrl','alt','delete']]), ('vt-cad',[['ctrl','alt','f2'],['ctrl','alt','delete']])]:
            qmp, wait = Mock(), Mock()
            grid.guest_keys(qmp, policy, wait)
            self.assertEqual([(call.args[0],[item['data'] for item in call.kwargs['keys']]) for call in qmp.send.call_args_list], [('send-key',keys) for keys in expected])
            self.assertEqual(wait.call_count, int(policy == 'vt-cad'))

    def test_standalone_parents_only(self):
        with tempfile.TemporaryDirectory() as tmp:
            fixture = Path(tmp); disk = fixture/'installed.qcow2'
            header = bytearray(512); struct.pack_into('>4sI',header,0,b'QFI\xfb',3); struct.pack_into('>I',header,20,9); struct.pack_into('>I',header,100,104); disk.write_bytes(header)
            grid.validate_parent(disk,'qcow2')
            for offset, value in [(8,1),(16,1),(72,4)]:
                bad = header.copy(); bad[offset + (7 if offset != 16 else 3)] = value; disk.write_bytes(bad)
                with self.assertRaises(ValueError): grid.validate_parent(disk,'qcow2')
            disk = fixture/'installed.vmdk'; header = bytearray(512); struct.pack_into('<4sI',header,0,b'KDMV',1); struct.pack_into('<QQ',header,28,1,1)
            desc = '# Disk DescriptorFile\nparentCID=ffffffff\ncreateType="monolithicSparse"\nRW 8192 SPARSE "installed.vmdk"\n'
            for text, ok in [(desc,True),(desc.replace('ffffffff','12345678'),False),(desc+'parentFileNameHint="bad"\n',False),(desc.replace('installed.vmdk','../other.vmdk'),False),(desc+'RW 8192 FLAT "device" 0\n',False)]:
                disk.write_bytes(header + text.encode().ljust(512,b'\0'))
                if ok: grid.validate_parent(disk,'vmdk')
                else:
                    with self.assertRaises(ValueError): grid.validate_parent(disk,'vmdk')

    def test_fixture_paths_and_new_trials_only(self):
        with tempfile.TemporaryDirectory() as tmp:
            lab = Path(tmp); fixture = lab/'fixture'; fixture.mkdir(); disk = fixture/'installed.raw'; disk.touch(); (fixture/'installed-vars.fd').touch()
            for invalid in ('../outside','C:device','CON','..','a/b'):
                with self.assertRaises(ValueError): grid.fixture_paths(lab,invalid,'trial','raw',False)
            with self.assertRaises(ValueError): grid.fixture_paths(lab,'fixture','fixture','raw',False)
            with self.assertRaises(ValueError): grid.fixture_paths(lab,'fixture','trial','raw',True)
            os.link(disk,fixture/'alias');
            with self.assertRaises(ValueError): grid.fixture_paths(lab,'fixture','trial','raw',False)

    def test_shutdown_observations_never_grant_a_return(self):
        for text, expected in [('','unobserved'), ('CLOUDOS_SHUTDOWN_CLEAN poweroff\r\n','poweroff'), ('CLOUDOS_SHUTDOWN_CLEAN reboot reason\n','reboot'), ('CLOUDOS_SHUTDOWN_CLEAN reboot','unobserved'), ('CLOUDOS_SHUTDOWN_CLEAN reboot\nCLOUDOS_SHUTDOWN_CLEAN poweroff\n','ambiguous')]:
            self.assertEqual(grid.shutdown_outcome(text), expected)
        with self.assertRaises(ValueError): clean_return('CLOUDOS_SHUTDOWN_CLEAN reboot\n', 2)
    def test_return_requires_clean_guest_reboot_and_new_reset(self):
        log = '\r\nCLOUDOS_SHUTDOWN_CLEAN reboot\r\n'
        self.assertTrue(clean_return(log, 1))
        self.assertFalse(clean_return(log, 0))
        self.assertFalse(clean_return(log.rstrip(), 1))
        for invalid in [log.replace('reboot','poweroff'), log + log, log+'CLOUDOS_ROOT_REFUSED\n']:
            with self.assertRaises(ValueError): clean_return(invalid, 1)
    def test_click_is_bound_to_reviewed_frame_and_inside_it(self):
        digest = 'a' * 64
        self.assertEqual(click_events(f'{digest} 639 479', digest, 640, 480)[1]['data']['value'], 32767)
        for answer in ('b' * 64 + ' 1 1', digest + ' 640 0', digest + ' -1 1', digest + ' 1 2 extra'):
            with self.assertRaises(ValueError):
                click_events(answer, digest, 640, 480)

    def test_real_userspace_identity_and_graphics_required(self):
        instance = 'a' * 32
        host = 'aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee'
        log = f'''INSTANCE={instance}
MODE=restore
PROC_CMDLINE=boot=cloudos root=cloudos cloudos.instance={instance} cloudos.slot=v0 cloudos.mode=restore cloudos.host={host}
overlay overlay rw,relatime,lowerdir=/run/cloudos-root/lower,upperdir=/run/upper
root 123 Xorg
Openbox
"desktop@ubuntu: ~": ("xterm" "XTerm")
dimensions: 1280x800
GRAPHICAL_SESSION_OK
'''
        verify_guest(log, instance, host, 'v0', 'restore', 'ubuntu')
        for old, new in [('Xorg', 'other'), ('cloudos.host='+host, 'cloudos.host=wrong'), ('MODE=restore', 'MODE=persist'), ('cloudos.slot=v0','cloudos.slot=v0 cloudos.slot=v1'), ('GRAPHICAL_SESSION_OK',''), ('overlay overlay', 'ext4 ext4')]:
            with self.assertRaises(ValueError):
                verify_guest(log.replace(old, new), instance, host, 'v0', 'restore', 'ubuntu')
