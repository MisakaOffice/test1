import io
from hashlib import sha256
import json
from pathlib import Path
import struct
import tarfile
import tempfile
from types import SimpleNamespace
import unittest

import package as media


ROOT_UUID = "c0d00512-6d4d-4fd1-8b00-182020261804"
PROFILE = {
    "schemaVersion": 1,
    "systemId": "win10-ltsc",
    "name": "Windows 10 LTSC 2021",
    "machineUuid": "60184d56-1224-4004-8b00-182020261204",
    "diskGuid": "60184d56-1224-4004-8b00-182020261804",
    "espPartUuid": "7bb10829-997b-4fab-a951-e3d2e76b2bbb",
    "cachePartUuid": "2817075b-9813-4e35-b195-ff1dacfee662",
    "baseSha256": "1" * 64,
    "blankSha256": "2" * 64,
}
LAN_VERBS = set("interfaces status enter discover lookup send accept reject cancel leave reference discard".split())
BLANK_POLICY = {key: value for key, value in PROFILE.items() if not key.endswith("Sha256")}
BLANK_POLICY.update({"templateDiskGuid": "60184d56-1224-4004-8b00-182020261805",
                     "templateEspPartUuid": "7bb10829-997b-4fab-a951-e3d2e76b2bbc",
                     "templateCachePartUuid": "2817075b-9813-4e35-b195-ff1dacfee663"})


def mock_binary():
    return b"\x7fELF\x02\x01\x01" + bytes(9) + b"\x02\x00\x3e\x00" + bytes(44)


def mock_windows_efi():
    data = bytearray(512)
    data[:2] = b"MZ"
    struct.pack_into("<I", data, 60, 64)
    data[64:70] = b"PE\0\0\x64\x86"
    struct.pack_into("<H", data, 64 + 20, 240)
    struct.pack_into("<H", data, 64 + 24, 0x20b)
    struct.pack_into("<H", data, 64 + 92, 10)
    struct.pack_into("<II", data, 64 + 168, 320, 8)
    return bytes(data)


BOOT_MANAGER = mock_windows_efi()
BCD_TEMPLATE = b"regf" + bytes(4092)
BLANK_POLICY.update(bootManagerSha256=sha256(BOOT_MANAGER).hexdigest(), bcdTemplateSha256=sha256(BCD_TEMPLATE).hexdigest())


class MediaContracts(unittest.TestCase):
    def test_target_bound_p3_update_has_no_boot_payload_and_rejects_wrong_uuid(self):
        target = "49252604-1820-4551-a202-000000000003"
        with tempfile.TemporaryDirectory() as workspace:
            parent = Path(workspace)
            base, output = parent / "base", parent / "output"
            (base / media.ESP).mkdir(parents=True)
            for member in media.BASE_FILES - {"manifest.json"}:
                (base / member).write_bytes(b"fixture")
            media.write_receipt(base, {"type": "base", "rootFilesystemUuid": ROOT_UUID})
            runtime, helper, profile = (parent / name for name in ("runtime", "helper", "profile"))
            runtime.write_bytes(mock_binary())
            helper.write_bytes(mock_binary())
            profile.write_text(json.dumps(PROFILE), encoding="utf-8")
            command = ["package", "--base", str(base), "--runtime", str(runtime), "--helper", str(helper),
                       "--profile", str(profile), "--install-scope", "p3-only", "--target-p3-uuid", target,
                       "--systems-helper", str(helper), "--out", str(output)]
            self.assertEqual(media.main(command), 0)
            self.assertEqual(media.main(["verify", str(output), "--expected-p3-uuid", target]), 0)
            self.assertEqual(media.main(["verify", str(output), "--expected-p3-uuid", ROOT_UUID]), 1)
            self.assertEqual(media.main(command), 1)
            manifest = json.loads((output / "manifest.json").read_bytes())
            self.assertEqual(manifest["installScope"], "p3-only")
            self.assertEqual(manifest["rootFilesystemUuid"], target)
            self.assertEqual(manifest["baseRootFilesystemUuid"], ROOT_UUID)
            self.assertFalse((output / "esp").exists())
            with tarfile.open(output / media.UPDATE_ARCHIVE) as archive:
                self.assertEqual({entry.name for entry in archive if entry.isfile()},
                                 {"etc/sudoers", media.PROFILE, media.RUNTIME, media.HELPER, "usr/local/libexec/cloudos-systems"})
                policy = archive.extractfile("etc/sudoers").read()
                self.assertIn(b"tci ALL=(root) NOPASSWD: /usr/local/libexec/cloudos-runtime maintenance pool-recover\n", policy)
                self.assertIn(b"tci ALL=(root) NOPASSWD: /usr/local/libexec/cloudos-runtime maintenance factory-rename\n", policy)
            files = {name: (b"fixture", 0o600) for name in manifest["inputs"] | {"etc/fstab": ""}}
            (output / media.UPDATE_ARCHIVE).unlink()
            media.archive_output(output / media.UPDATE_ARCHIVE, lambda archive: media.add_entries(archive, files, {}))
            (output / "SHA256SUMS").unlink()
            media.write_receipt(output, manifest)
            with self.assertRaisesRegex(ValueError, "outside P3-only scope"):
                media.verify(output)

    def test_debug_build_cannot_be_labelled_product(self):
        tagged = b"\nbuild\t-tags=cloudos_image_debug\nbuild\t-trimpath=true\n"
        media.check_image_debug_build(tagged, True)
        media.check_image_debug_build(b"ordinary runtime", False)
        for payload, requested in ((tagged, False), (b"ordinary runtime", True), (b"\nbuild\t-tags=second,cloudos_image_debug\n", False)):
            with self.assertRaises(ValueError):
                media.check_image_debug_build(payload, requested)
    def test_local_boot_does_not_offer_a_shell_or_live_overlay(self):
        config = media.grub_config(ROOT_UUID)
        self.assertIn(f"search --no-floppy --fs-uuid --set=root {ROOT_UUID}", config)
        self.assertIn(f"root=UUID={ROOT_UUID} rootfstype=ext4 ro boot=local", config)
        self.assertIn("/boot/cloudos-gui/vmlinuz", config)
        self.assertIn("initrd /boot/cloudos-gui/initrd.img", config)
        self.assertIn('set superusers=""', config)
        self.assertIn("--unrestricted", config)
        self.assertNotIn("ttyS1", config)
        self.assertNotIn("boot=live", config)
        with self.assertRaises(ValueError):
            media.grub_config(f"{ROOT_UUID}\nterminal_input serial")

    def test_profile_rejects_ambiguous_identifiers_or_paths(self):
        payload = json.dumps(PROFILE).encode()
        self.assertEqual(media.profile_system_id(payload), "win10-ltsc")
        for invalid in (
            payload.replace(b"win10-ltsc", b"../win10"),
            payload.replace(b'"schemaVersion": 1', b'"schemaVersion": 1, "schemaVersion": 1'),
            payload.replace(PROFILE["cachePartUuid"].encode(), PROFILE["espPartUuid"].upper().encode()),
            payload.replace(b'"baseSha256"', b'"helper"'),
        ):
            with self.subTest(invalid=invalid):
                with self.assertRaises(ValueError):
                    media.profile_system_id(invalid)

    def test_sudo_is_limited_to_the_registered_desktop(self):
        policy = media.sudoers("win10-ltsc")
        self.assertIn("/usr/local/libexec/cloudos-runtime discover", policy)
        self.assertIn("desktop-start --system-id win10-ltsc", policy)
        self.assertIn("--mode restore --snapshot factory-baseline", policy)
        for forbidden in ("NOPASSWD: ALL", "cloudos-factory-native", " gui", "materialize", "reboot", "*"):
            self.assertNotIn(forbidden, policy)
        self.assertNotIn("NOPASSWD", media.sudoers(None))

    def test_versioned_ui_can_consume_but_not_issue_maintenance_grants(self):
        policy = media.sudoers("win10-ltsc", image_updates=True)
        operations = [line.split("desktop-image ")[1] for line in policy.splitlines() if "desktop-image " in line]
        self.assertCountEqual(operations, [f"--system-id win10-ltsc --operation {action}" for action in
                                          ("update", "resume", "publish", "discard", "rollback")])
        self.assertNotIn("image-authorize", policy)
        self.assertNotIn("baseline-init", policy)
        self.assertNotIn("*", policy)
        self.assertNotIn("desktop-image", media.sudoers("win10-ltsc"))

    def test_portable_policy_names_one_system_and_limits_arguments(self):
        policy = media.sudoers("win10-ltsc", image_updates=True)
        self.assertIn("desktop-portable-devices win10-ltsc", policy)
        self.assertIn("^desktop-portable-import win10-ltsc media-[0-9a-f]", policy)
        self.assertNotIn("internal-portable-worker", policy)
        self.assertNotIn("desktop-portable-", media.sudoers("win10-ltsc"))

    def test_lan_policy_exposes_only_literal_commands(self):
        policy = media.sudoers("win10-ltsc", image_updates=True)
        allowed = {line.split(" desktop-lan ", 1)[1] for line in policy.splitlines() if " desktop-lan " in line}
        self.assertEqual(allowed, LAN_VERBS)
        self.assertNotIn("internal-lan", policy)

    def test_blank_lan_policy_can_use_full_registered_ui_without_changing_sudoers(self):
        policy = media.sudoers(None, blank_system_id="win10-ltsc")
        self.assertIn("maintenance pool-recover\n", policy)
        self.assertIn("maintenance factory-rename\n", policy)
        registered = media.sudoers("win10-ltsc", image_updates=True)
        self.assertEqual(policy.splitlines(), [line for line in registered.splitlines() if " desktop-mode " not in line])
        for forbidden in ("NOPASSWD: ALL", "image-authorize", "lan-provision", "internal-lan", "baseline-init", "*"):
            self.assertNotIn(forbidden, policy)
        with self.assertRaises(ValueError):
            media.sudoers(None, blank_system_id="* allow anything")

    def test_blank_package_contains_enrollment_policy_local_boot_assets_and_no_factory_profile(self):
        with tempfile.TemporaryDirectory() as workspace:
            parent = Path(workspace)
            base, output = parent / "base", parent / "output"
            (base / media.ESP).mkdir(parents=True)
            output.mkdir()
            for member in media.BASE_FILES - {"manifest.json"}:
                (base / member).write_bytes(b"fixture")
            media.write_receipt(base, {"type": "base", "rootFilesystemUuid": ROOT_UUID})
            policy, boot, bcd = parent / "policy.json", parent / "bootmgfw.efi", parent / "BCD"
            policy.write_bytes(json.dumps(BLANK_POLICY).encode())
            boot.write_bytes(BOOT_MANAGER)
            bcd.write_bytes(BCD_TEMPLATE)
            runtime, helper = parent / "runtime", parent / "helper"
            runtime.write_bytes(mock_binary() + b"desktop-lan")
            helper.write_bytes(mock_binary())
            authorizer = parent / "authorizer"
            authorizer.write_bytes(mock_binary())
            provision = parent / "provision"
            provision.write_bytes(mock_binary() + b"provision fixture")
            client = parent / "client"
            (client / "out/main").mkdir(parents=True)
            (client / "out/preload").mkdir()
            (client / "out/renderer/assets").mkdir(parents=True)
            (client / "package.json").write_bytes(b'{"main":"out/main/index.js"}')
            markers = " ".join(f"cloudos:desktop-lan-{verb}" for verb in LAN_VERBS).encode()
            (client / "out/main/index.js").write_bytes(b"desktop-start desktop-image factoryBaseline boot-selector " + markers)
            (client / "out/preload/index.js").write_bytes(b"desktop-start desktop-image " + markers)
            (client / "out/renderer/index.html").write_bytes(b'<script src="./assets/index.js"></script>')
            (client / "out/renderer/assets/index.js").write_bytes("启动系统 局域网同传 factory-baseline".encode())
            args = SimpleNamespace(base=base, runtime=runtime, helper=helper, profile=None,
                                   lan_first_install=policy, lan_boot_manager=boot, lan_bcd_template=bcd, lan_client=client,
                                   image_authorizer=authorizer, lan_provision=provision, qa_probe=None, qa_logs=False, qa_unit=None)
            for path, original, field in ((boot, BOOT_MANAGER, "bootManagerSha256"), (bcd, BCD_TEMPLATE, "bcdTemplateSha256")):
                with self.subTest(field=field):
                    path.write_bytes(original[:-1] + b"\x01")
                    with self.assertRaisesRegex(ValueError, field):
                        media.build_update(args, output)
                    self.assertFalse((output / media.UPDATE_ARCHIVE).exists())
                    path.write_bytes(original)
            media.build_update(args, output)
            media.verify(output)
            manifest = json.loads((output / "manifest.json").read_bytes())
            self.assertEqual(manifest["type"], "lan-first-install")
            self.assertEqual(manifest["systemId"], "win10-ltsc")
            with tarfile.open(output / media.UPDATE_ARCHIVE, "r:gz") as archive:
                self.assertNotIn(media.PROFILE, archive.getnames())
                for name in (media.LAN_FIRST_INSTALL, f"{media.LAN_BOOT}/bootmgfw.efi", f"{media.LAN_BOOT}/BCD", "etc/sudoers"):
                    member = archive.getmember(name)
                    self.assertEqual((member.uid, member.gid, member.mode), (0, 0, 0o440 if name == "etc/sudoers" else 0o600))
                self.assertIn(b"desktop-lan discard\n", archive.extractfile("etc/sudoers").read())
                self.assertIn(b"desktop-lan send\n", archive.extractfile("etc/sudoers").read())
                self.assertIn(b"desktop-image --system-id win10-ltsc --operation update", archive.extractfile("etc/sudoers").read())
                self.assertNotIn(b"image-authorize", archive.extractfile("etc/sudoers").read())
                policy_document = json.loads(archive.extractfile(media.LAN_FIRST_INSTALL).read())
                for name, field in (("bootmgfw.efi", "bootManagerSha256"), ("BCD", "bcdTemplateSha256")):
                    path = f"{media.LAN_BOOT}/{name}"
                    self.assertEqual(sha256(archive.extractfile(path).read()).hexdigest(), policy_document[field])
                    self.assertEqual(manifest["inputs"][path], policy_document[field])
                self.assertNotIn("usr/local/sbin/cloudos-image-authorize", archive.getnames())
                provision_name = "usr/local/sbin/cloudos-lan-provision"
                tool = archive.getmember(provision_name)
                self.assertTrue(tool.isfile())
                self.assertEqual((tool.uid, tool.gid, tool.mode), (0, 0, 0o700))
                self.assertEqual(archive.extractfile(tool).read(), provision.read_bytes())
                self.assertEqual(manifest["inputs"][provision_name], media.digest(provision))
                self.assertNotIn(b"cloudos-lan-provision", archive.extractfile("etc/sudoers").read())
            provision.write_bytes(b"not a Linux binary")
            with self.assertRaisesRegex(ValueError, "must be a Linux amd64 ELF"):
                media.build_update(args, output)
            provision.write_bytes(mock_binary())
            with self.assertRaises(ValueError):
                media.build_update(SimpleNamespace(**(vars(args) | {"lan_bcd_template": None})), output)
            self.assertNotIn("usr/local/sbin/cloudos-image-authorize", manifest["inputs"])

    def test_blank_policy_rejects_unknown_inputs_and_invalid_template_identity(self):
        self.assertEqual(media.blank_policy_system_id(json.dumps(BLANK_POLICY).encode()), "win10-ltsc")
        for bad_policy in (BLANK_POLICY | {"diskPath": "/dev/sda"}, BLANK_POLICY | {"templateCachePartUuid": BLANK_POLICY["templateDiskGuid"]},
                           BLANK_POLICY | {"bootManagerSha256": "A" * 64}, BLANK_POLICY | {"bcdTemplateSha256": None},
                           {key: value for key, value in BLANK_POLICY.items() if not key.endswith("Sha256")}):
            with self.assertRaises(ValueError):
                media.blank_policy_system_id(json.dumps(bad_policy).encode())

    def test_legacy_registrations_and_privileged_access_are_not_inherited(self):
        for path in (
            "etc/tci/desktop-volume.json", "etc/tci/native-vhdx.json",
            "tci/systems/manifest.json", "etc/sudoers.d/live",
            "etc/systemd/system/multi-user.target.wants/ssh.service",
            "etc/systemd/system/cloudos-gui-acceptance.service", "etc/ssh/sshd_config",
            "var/lib/cloudos-factory-native/mode.json", "root/.ssh/authorized_keys",
            "usr/local/libexec/cloudos-runtime", "home/tci/.Xauthority", "boot/grub/grub.cfg",
        ):
            self.assertFalse(media.keep_base_path(path), path)
        self.assertTrue(media.keep_base_path("usr/lib/cloudos-electron/electron"))
        self.assertTrue(media.keep_base_path("usr/lib/modules/6.1.0-57-amd64"))

    def test_no_qa_without_probe_and_explicit_qa_is_not_privileged(self):
        with self.assertRaises(ValueError):
            media.qa_entries(None, logs=True, unit=None)
        binary = b"\x7fELF\x02\x01\x01" + bytes(9) + b"\x02\x00\x3e\x00" + bytes(44)
        entries = media.qa_entries(binary, logs=True, unit=None)
        self.assertEqual(entries[media.QA_BIN][1], 0o755)
        service = entries[media.QA_UNIT][0].decode()
        for line in ("User=tci", "SupplementaryGroups=dialout", "DeviceAllow=/dev/ttyS1 rw",
                     "Environment=DISPLAY=:1", "Environment=XAUTHORITY=/home/tci/.Xauthority",
                     "WantedBy=multi-user.target", "NoNewPrivileges=yes", "ExecCondition=/usr/bin/test -c /dev/ttyS1"):
            self.assertIn(line, service)
        self.assertNotIn("/bin/sh", service)
        with self.assertRaises(ValueError):
            media.qa_entries(binary, logs=False, unit=b"[Service]\nUser=root\n")

    def test_archive_metadata_keeps_modes_and_symlinks(self):
        buffer = io.BytesIO()
        with tarfile.open(fileobj=buffer, mode="w") as archive:
            media.add_entries(archive, {"etc/tci/factory-native.json": (b"{}", 0o600)},
                              {"etc/systemd/system/ssh.service": "/dev/null"})
        buffer.seek(0)
        with tarfile.open(fileobj=buffer, mode="r") as archive:
            profile = archive.getmember("etc/tci/factory-native.json")
            self.assertEqual((profile.uid, profile.gid, profile.mode), (0, 0, 0o600))
            self.assertEqual(archive.getmember("etc/systemd/system/ssh.service").linkname, "/dev/null")

    def test_legacy_privileged_tools_do_not_keep_setid(self):
        self.assertEqual(media.base_mode("usr/bin/ntfs-3g", 0o104755), 0o755)
        self.assertEqual(media.base_mode("usr/bin/sudo", 0o104755), 0o4755)
        self.assertEqual(media.base_mode("usr/lib/xorg/Xorg.wrap", 0o106755), 0o6755)
        self.assertEqual(media.base_mode("usr/lib/cloudos-electron", 0o40775), 0o755)

    def test_escaped_systemd_names_are_literal_posix_paths(self):
        unit = r"usr/lib/systemd/system/system-systemd\x2dcryptsetup.slice"
        self.assertEqual(media.archive_name(unit), unit)
        for path in ("/etc/passwd", "../etc/passwd", "usr/../etc/passwd", "A:/not-posix"):
            with self.assertRaises(ValueError):
                media.archive_name(path)

    def test_shipped_units_keep_electron_off_root_and_serial(self):
        self.assertIn("User=tci", media.GUI_UNIT)
        self.assertIn("ExecStart=/usr/bin/electron /opt/tci/cloudos/admin-client", media.GUI_UNIT)
        self.assertIn("CLOUDOS_UI_MODE=boot-selector", media.GUI_UNIT)
        self.assertIn("-nolisten tcp", media.SESSION_UNIT)
        self.assertNotIn("cloudos-boot-menu", media.SESSION_UNIT)
        systemd = Path(media.__file__).parents[2] / "systemd"
        for unit in (media.GUI_UNIT, (systemd / "cloudos-gui.service").read_text(encoding="utf-8")):
            self.assertIn("UnsetEnvironment=ELECTRON_DISABLE_SANDBOX", unit)
            self.assertNotIn("Environment=ELECTRON_DISABLE_SANDBOX=1", unit)
            self.assertNotIn("--no-sandbox", unit)
        for unit in (media.SESSION_UNIT, (systemd / "cloudos-gui-session.service").read_text(encoding="utf-8")):
            for directive in ("After=", "Wants="):
                dependencies = next(line.removeprefix(directive).split() for line in unit.splitlines() if line.startswith(directive))
                self.assertIn("systemd-remount-fs.service", dependencies)
        self.assertNotIn("ttyS1", media.SESSION_UNIT)


if __name__ == "__main__":
    unittest.main()
