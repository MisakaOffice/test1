import json
from pathlib import Path
import tempfile
import unittest

import handoff


INSTANCE = '0123456789abcdef0123456789abcdef'
PART = '02345678-1234-1234-1234-123456789abc'
FS = '12345678-1234-1234-1234-123456789abc'
REQUEST = {'Manifest': {'InstanceID': INSTANCE, 'HostPARTUUID': PART,
                        'Files': [f'/cloudos-linux/{INSTANCE}/v0/{name}' for name in ('kernel', 'initrd', 'root.ext4')]},
           'Pool': {'PartitionTable': 'gpt', 'Filesystem': 'ext4', 'PARTUUID': PART, 'FSUUID': FS},
           'Slot': 'v0', 'Mode': 'restore'}


class HandoffTests(unittest.TestCase):
    def test_render_actual_menu_and_fail_closed_order(self):
        with tempfile.TemporaryDirectory() as tmp:
            output = Path(tmp) / 'stage'
            handoff.render(json.dumps(REQUEST).encode(), output, '/EFI/qa-return/check.cfg')
            cfg = (output / 'grub.cfg').read_text()
            entry = json.loads((output / 'entry.json').read_bytes())
            self.assertIn(entry['Fragment'], cfg)
            self.assertIn('boot=cloudos root=cloudos cloudos.host=' + PART, cfg)
            self.assertIn('search --no-floppy --fs-uuid --set=root ' + FS, cfg)
            self.assertIn('QA test fallback', cfg)
            self.assertLess(cfg.index('save_env -f'), cfg.index('set next_entry=unverified'))
            self.assertLess(cfg.index('set next_entry=unverified'), cfg.rindex('load_env -f'))
            self.assertLess(cfg.rindex('load_env -f'), cfg.index('set default=$requested'))
            self.assertIn('if [ "$default" = "' + entry['ID'] + '" ]; then\n' + entry['Fragment'], cfg)
            self.assertEqual(handoff.read_env((output / 'armed.grubenv').read_bytes()), entry['ID'])
            self.assertEqual(handoff.read_env((output / 'grubenv').read_bytes()), '')

    def test_reject_unsafe_fallback_and_bad_inventory(self):
        for path in ('/EFI/BOOT/grub.cfg', '/EFI/qa-return/../BOOT/grub.cfg', '/EFI/qa-return/a.cfg;halt', '/EFI/qa-return/$root.cfg'):
            with self.assertRaises(ValueError):
                handoff.fallback(path)
        with tempfile.TemporaryDirectory() as tmp, self.assertRaises(ValueError):
            handoff.render(json.dumps(dict(REQUEST, Mode='restore rw')).encode(), Path(tmp) / 'bad', None)

    def test_two_boot_evidence(self):
        entry = handoff.menu(json.dumps(REQUEST).encode())
        cmdline = entry['Fragment'].split('    linux ')[1].split('\n')[0].split(' ', 1)[1]
        first = 'QA-GRUB once ' + entry['ID'] + '\n[    0.00] Kernel command line: ' + cmdline + '\n'
        second = 'QA-GRUB fallback test\nTEST-RETURN-REACHED\n'
        empty = handoff.envblock('')
        handoff.verify(entry, first, second, empty, 'test', 'TEST-RETURN-REACHED')
        once = 'QA-GRUB once ' + entry['ID']
        fallback = 'QA-GRUB fallback cloudos'
        mirrored = fallback + fallback + '\r\nDESKTOP-READY\n'
        handoff.verify(entry, first.replace(once, once * 2), mirrored, empty, 'cloudos', 'DESKTOP-READY')
        for extra in [fallback + '\n', fallback, 'QA-GRUB fallback test\n', 'QA-GRUB once unknown\n']:
            with self.assertRaises(ValueError):
                handoff.verify(entry, first, extra + mirrored, empty, 'cloudos', 'DESKTOP-READY')
        for first_log, second_log, env in [(first, first + second, empty), (second, second, empty),
                                            (first, second, handoff.envblock(entry['ID'])),
                                            (first, second, b''), (first, second, b'#' * 1024),
                                            (first.replace('root=cloudos', 'root=bad'), second, empty),
                                            (first, 'QA-GRUB fallback test\n', empty)]:
            with self.assertRaises(ValueError):
                handoff.verify(entry, first_log, second_log, env, 'test', 'TEST-RETURN-REACHED')
