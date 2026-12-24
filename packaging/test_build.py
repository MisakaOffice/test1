import hashlib
import io
import tarfile
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import build


def read_deb(raw):
    archive = io.BytesIO(raw)
    assert archive.read(8) == b"!<arch>\n"
    members = {}
    while header := archive.read(60):
        assert header[58:] == b"`\n"
        size = int(header[48:58])
        members[header[:16].strip().decode()] = archive.read(size)
        if size % 2:
            assert archive.read(1) == b"\n"
    assert list(members) == ["debian-binary", "control.tar.gz", "data.tar.gz"]
    assert members["debian-binary"] == b"2.0\n"
    return members


def unpack(data):
    with tarfile.open(fileobj=io.BytesIO(data), mode="r:gz") as archive:
        return {item.name: (item, archive.extractfile(item).read()) for item in archive}


class PackagingTests(unittest.TestCase):
    def test_ipxe_download_checks_cache_and_rejects_tampering(self):
        with tempfile.TemporaryDirectory() as folder, patch('urllib.request.urlopen') as fetch:
            cache = Path(folder)
            data = b'verified asset'
            digest = hashlib.sha256(data).hexdigest()
            fetch.return_value = io.BytesIO(b'wrong asset')
            with self.assertRaisesRegex(ValueError, 'SHA256'):
                build.ipxe.cached(cache, 'fixture.deb', digest)
            self.assertEqual(list(cache.iterdir()), [])
            fetch.return_value = io.BytesIO(data)
            self.assertEqual(build.ipxe.cached(cache, 'fixture.deb', digest), data)
            fetch.reset_mock()
            self.assertEqual(build.ipxe.cached(cache, 'fixture.deb', digest), data)
            (cache / 'fixture.deb').write_bytes(b'tampered')
            with self.assertRaisesRegex(ValueError, 'SHA256'):
                build.ipxe.cached(cache, 'fixture.deb', digest)
            fetch.assert_not_called()

    def test_ipxe_verified_payload(self):
        cache = build.ROOT / '.tmp/ipxe'
        if not all((cache / name).exists() for name in build.ipxe.PINS):
            self.skipTest('Run python -B packaging/ipxe.py to cache Debian inputs')
        with patch('urllib.request.urlopen', side_effect=AssertionError('unexpected network')):
            payload = build.ipxe.payload(cache)
        for filename, digest in build.ipxe.BOOT_HASHES.items():
            self.assertEqual(hashlib.sha256(payload['netboot/' + filename]).hexdigest(), digest)
        self.assertIn(b'GNU GENERAL PUBLIC LICENSE', payload['ipxe/COPYING.GPLv2'])
        self.assertIn(b'Michael Brown', payload['ipxe/copyright'])
        self.assertIn(b'dpkg-source -x', payload['ipxe/SOURCE.txt'])
        for name in build.ipxe.PINS:
            if not name.endswith('.deb'):
                self.assertEqual(payload['ipxe/' + name], (cache / name).read_bytes())

    def fixture(self):
        return {path: path.encode() for path in build.ipxe.PATHS}

    def test_windows_guestool_includes_explicit_setup(self):
        script = (Path(__file__).parent / "windows.nsi").read_text()
        self.assertIn('windows-service-install.ps1', script)
        self.assertIn('agent.example.json', script)
        self.assertIn('IfSilent noagent', script)
        self.assertIn('IDNO noagent', script)
        self.assertIn('ExecWait', script)
        self.assertNotIn('-ExecutionPolicy Bypass', script)
        self.assertNotIn('enrollment_token', script)

    def test_desktops_use_native_only_tag(self):
        with tempfile.TemporaryDirectory() as folder, patch.object(build.subprocess, "run") as run:
            for product in ("cluster", "guestool"):
                for target in ("windows", "linux"):
                    build.compile_go(Path(folder), product, target)
                    command = run.call_args.args[0]
                    self.assertEqual(command[command.index("-tags") + 1], "mygo_nowebview")
                    source_dir = "manager" if product == "cluster" else product
                    self.assertEqual(run.call_args.kwargs["cwd"], build.ROOT / source_dir / "desktop")

    def test_guestool_reports_release_version(self):
        with tempfile.TemporaryDirectory() as folder, patch.object(build.subprocess, 'run') as run:
            build.compile_go(Path(folder), 'guestool', 'linux', '1.2.0')
            self.assertIn('clouddesktop/guestool/internal/inventory.Version=1.2.0', ' '.join(map(str, run.call_args_list[0].args[0])))

    def test_cluster_reports_release_version(self):
        with tempfile.TemporaryDirectory() as folder, patch.object(build.subprocess, 'run') as run:
            build.compile_go(Path(folder), 'cluster', 'linux', '1.2.0')
            self.assertIn('-X main.version=1.2.0', ' '.join(map(str, run.call_args_list[0].args[0])))

    def test_linux_payloads(self):
        for product, daemon, control in [("cluster", "cluster-server", "clusterctl"),
                                         ("guestool", "guestool-linux", "guestoolctl")]:
            with self.subTest(product=product):
                desktop = f"{product}-desktop"
                binaries = {name: name.encode() for name in (daemon, control, desktop)}
                core = "cluster-server" if product == "cluster" else "guestool-service"
                unit = "cloudos-cluster-server" if product == "cluster" else "guestool-linux"
                service = f"./usr/lib/systemd/system/{unit}.service"
                launcher = f"./usr/share/applications/cloudos-{desktop}.desktop"
                for package in (core, desktop):
                    assets = self.fixture() if product == 'cluster' else {}
                    raw = build.deb(package, "1.2.3", binaries, assets)
                    self.assertEqual(raw, build.deb(package, "1.2.3", binaries, assets))
                    members = read_deb(raw)
                    metadata = unpack(members["control.tar.gz"])
                    self.assertNotIn("./postinst", metadata)
                    fields = metadata["./control"][1].decode()
                    self.assertIn(f"Package: cloudos-{package}\n", fields)
                    self.assertIn("Version: 1.2.3\nArchitecture: amd64\n", fields)
                    self.assertEqual("libgtk" in fields, package == desktop)
                    self.assertEqual("cloudos-guestool-service (= 1.2.3)" in fields,
                                     package == "guestool-desktop")
                    files = unpack(members["data.tar.gz"])
                    for path, (info, content) in files.items():
                        self.assertEqual((info.uid, info.gid, info.mtime), (0, 0, 0))
                        self.assertEqual(info.mode, 0o755 if path.startswith("./usr/bin/") else 0o644)
                        if path.startswith("./usr/bin/"):
                            self.assertEqual(content, binaries[Path(path).name])
                    if package == desktop:
                        expected = {launcher, f"./usr/bin/{desktop}"}
                        if product == 'guestool':
                            expected.add('./etc/xdg/autostart/cloudos-guestool.desktop')
                        else:
                            for name, data in assets.items():
                                prefix = 'cloudos-cluster' if name.startswith('netboot/') else 'doc/cloudos-cluster-desktop'
                                path = f'./usr/share/{prefix}/{name}'
                                expected.add(path)
                                self.assertEqual(files[path][1], data)
                        self.assertEqual(set(files), expected)
                        self.assertIn(f"Exec=/usr/bin/{desktop}\n", files[launcher][1].decode())
                    else:
                        self.assertEqual(set(files), {service, f"./usr/bin/{daemon}", f"./usr/bin/{control}"})
                        unit_text = files[service][1].decode()
                args = " -dir /var/lib/cloudos-cluster" if product == "cluster" else ""
                self.assertIn(f"ExecStart=/usr/bin/{daemon}{args}\n", unit_text)
                if product == "guestool":
                    self.assertIn("RuntimeDirectory=guestool\nRuntimeDirectoryMode=0750\n", unit_text)
                    self.assertNotIn("ConditionPathExists=/etc/guestool/agent.json", unit_text)
                    self.assertIn("Environment=CONFIG_PATH=/etc/guestool/agent.json\n", unit_text)
                else:
                    self.assertIn("StateDirectory=cloudos-cluster\nStateDirectoryMode=0700\n", unit_text)

    def test_native_installer_reproducible(self):
        try:
            compiler = build.makensis()
        except SystemExit as error:
            self.skipTest(str(error))
        for product in ("cluster", "guestool"):
            results = []
            for _ in range(2):
                with tempfile.TemporaryDirectory() as folder:
                    stage = Path(folder)
                    for name in build.commands(product, "windows"):
                        (stage / f"{name}.exe").write_bytes(name.encode())
                    assets = self.fixture() if product == 'cluster' else {}
                    installer = build.windows(compiler, stage, product, "1.2.3", assets)
                    for path, data in assets.items():
                        self.assertEqual((stage / path).read_bytes(), data)
                    results.append(installer.read_bytes())
            self.assertEqual(results[0][:2], b"MZ")
            self.assertEqual(results[0], results[1])

    def test_shortcuts_only_open_desktops(self):
        script = (Path(__file__).parent / "windows.nsi").read_text()
        shortcuts = [line.strip() for line in script.splitlines() if line.strip().startswith("CreateShortcut ")]
        self.assertTrue(shortcuts)
        for line in shortcuts:
            self.assertTrue(line.endswith((r'"$INSTDIR\${PRODUCT}-desktop.exe"', r'"$INSTDIR\guestool-desktop.exe" "-tray"')))
        self.assertNotIn("RMDir /r", script)


if __name__ == "__main__":
    unittest.main()
