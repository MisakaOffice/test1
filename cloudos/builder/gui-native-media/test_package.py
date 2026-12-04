import io
import json
import tarfile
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


class MediaContracts(unittest.TestCase):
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
        self.assertNotIn("ttyS1", media.SESSION_UNIT)


if __name__ == "__main__":
    unittest.main()
