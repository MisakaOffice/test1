import gzip
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest

from diag import make_diagnostics


def unpack(blob):
    data = gzip.decompress(blob)
    files = {}
    offset = 0
    while True:
        assert data[offset:offset + 6] == b'070701'
        header = [int(data[offset + index:offset + index + 8], 16) for index in range(6, 110, 8)]
        start = offset + 110
        name = data[start:start + header[11] - 1].decode()
        assert data[start + header[11] - 1] == 0
        start = (start + header[11] + 3) & ~3
        if name == 'TRAILER!!!':
            assert not any(data[start:])
            return files
        files[name] = (header[1], data[start:start + header[6]])
        offset = (start + header[6] + 3) & ~3


class Diagnostics(unittest.TestCase):
    def shell(self):
        shell = shutil.which('sh') or shutil.which('bash') or 'C:/Program Files/Git/bin/sh.exe'
        if not (shutil.which(shell) or Path(shell).is_file()):
            self.skipTest('requires POSIX sh')
        return shell

    def test_reproducible_additive_archive(self):
        self.assertEqual(make_diagnostics(), make_diagnostics())
        files = unpack(make_diagnostics())
        self.assertEqual(set(files), {'conf/conf.d/cloudos-gui-diag', 'scripts/init-top/cloudos-gui-diag',
                                      'cloudos-gui-diag.service', 'cloudos-gui-diag.sh'})
        self.assertEqual(files['scripts/init-top/cloudos-gui-diag'][0], 0o100755)
        unit = files['cloudos-gui-diag.service'][1]
        self.assertIn(b'Type=oneshot', unit)
        self.assertIn(b'ExecStart=/bin/sh /run/cloudos-gui-diag/collect.sh', unit)
        self.assertNotIn(b'TTYPath=', unit)

    def test_cached_order_preserved_and_runtime_only(self):
        shell = self.shell()
        files = unpack(make_diagnostics())
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            for name, (_, data) in files.items():
                path = root / name
                path.parent.mkdir(exist_ok=True, parents=True)
                path.write_bytes(data)
                if name.endswith(('.sh', 'cloudos-gui-diag')):
                    subprocess.run([shell, '-n', name], cwd=root, check=True)
            order = root / 'scripts/init-top/ORDER'
            order.write_bytes(b'echo original\n')
            (root / 'run').mkdir()
            for enabled in (False, True):
                (root / 'cmdline').write_text('systemd.wants=cloudos-gui-diagnostics.service' if enabled else 'quiet')
                conf = files['conf/conf.d/cloudos-gui-diag'][1].decode().replace('/proc/cmdline', './cmdline').replace('/scripts/', './scripts/')
                (root / 'conf-test').write_bytes(conf.encode())
                subprocess.run([shell, '-c', '. ./conf-test; . ./conf-test'], cwd=root, check=True)
                self.assertTrue(order.read_bytes().startswith(b'echo original\n'))
                self.assertEqual(order.read_bytes().count(b'scripts/init-top/cloudos-gui-diag'), int(enabled))
            hook = files['scripts/init-top/cloudos-gui-diag'][1].decode().replace('/run/', './run/').replace('/cloudos-gui-diag.', './cloudos-gui-diag.')
            subprocess.run([shell, '-c', hook], cwd=root, check=True)
            self.assertEqual((root / 'run/systemd/system/cloudos-gui-diagnostics.service').read_bytes(), files['cloudos-gui-diag.service'][1])
            self.assertEqual((root / 'run/cloudos-gui-diag/collect.sh').read_bytes(), files['cloudos-gui-diag.sh'][1])

    def test_two_buffered_snapshots_survive_failed_xprop(self):
        script = unpack(make_diagnostics())['cloudos-gui-diag.sh'][1].decode()
        script = script.replace('/run/cloudos-gui-diag', '.').replace('>/dev/ttyS0', '>>./serial')
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            setup = '''sleep() { echo "$1" >> sleeps; }
uptime_seconds() { echo 1; }
id() { echo 1000; }
pgrep() { return 1; }
ps() { echo 'desktop Xorg openbox'; }
timeout() { case "$*" in *xwininfo*) echo 'dynamic title ("xterm" "XTerm")';; *journalctl*) echo PROBE_JOURNAL;; *) return 1;; esac; }
'''
            (root / 'run-test').write_bytes(script.replace('start=$(uptime_seconds)', setup + 'start=$(uptime_seconds)').encode())
            subprocess.run([self.shell(), 'run-test'], cwd=root, check=True, timeout=10)
            self.assertEqual((root / 'sleeps').read_text().splitlines(), ['30', '70'])
            serial = (root / 'serial').read_text()
            for delay in [30, 70]:
                block = serial.split(f'CLOUDOS_GUI_DIAG_BEGIN t={delay}\n')[1].split(f'CLOUDOS_GUI_DIAG_END t={delay}\n')[0]
                self.assertIn('("xterm" "XTerm")', block)
                self.assertIn('PROBE_JOURNAL', block)


if __name__ == '__main__':
    unittest.main()
