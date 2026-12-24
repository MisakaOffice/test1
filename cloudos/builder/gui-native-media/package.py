import argparse
import gzip
import hashlib
import io
import json
import re
import shutil
import stat
import struct
import subprocess
import sys
import tarfile
import tempfile
import unicodedata
from pathlib import Path, PurePosixPath


EPOCH = 1733011200
CLIENT = "opt/tci/cloudos/admin-client"
LIBEXEC = "usr/local/libexec"
RUNTIME = f"{LIBEXEC}/cloudos-runtime"
HELPER = f"{LIBEXEC}/cloudos-factory-native"
FACTORY_EFI = f"{LIBEXEC}/cloudos-factory.efi"
FACTORY_SUM = FACTORY_EFI + ".sha256"
DEFAULTBOOT_EFI = f"{LIBEXEC}/cloudos-defaultboot.efi"
DEFAULTBOOT_SUM = DEFAULTBOOT_EFI + ".sha256"
SYSTEMS = f"{LIBEXEC}/cloudos-systems"
LINUX_HELPERS = (f"{LIBEXEC}/cloudos-linux-root", f"{LIBEXEC}/cloudos-linux-shutdown")
PROFILE = "etc/tci/factory-native.json"
LAN_FIRST_INSTALL = "etc/tci/lan-first-install.json"
LAN_BOOT = "etc/tci/lan-first-install-boot"
UNITS = "etc/systemd/system"
WANTS = f"{UNITS}/multi-user.target.wants"
QA_NAME = "cloudos-gui-acceptance"
QA_BIN = f"{LIBEXEC}/{QA_NAME}"
QA_UNIT = f"{UNITS}/{QA_NAME}.service"
ESP = "esp/EFI/CloudOS"
P3_BOOT = "boot/cloudos-gui"
ROOT_ARCHIVE = "p3-root.tar.gz"
UPDATE_ARCHIVE = "p3-update.tar.gz"
BASE_FILES = {ROOT_ARCHIVE, "manifest.json", *(f"{ESP}/{name}" for name in (
    "shimx64.efi", "grubx64.efi", "mmx64.efi", "grub.cfg"
))}
PROFILE_FIELDS = {
    "schemaVersion", "systemId", "name", "machineUuid", "diskGuid", "espPartUuid", "cachePartUuid",
    "baseSha256", "blankSha256",
}
LAN_TEMPLATE_FIELDS = {"templateDiskGuid", "templateEspPartUuid", "templateCachePartUuid"}
LAN_BOOT_PINS = {"bootmgfw.efi": "bootManagerSha256", "BCD": "bcdTemplateSha256"}
COLD_BCD_SHA256 = "4cc64731c910d11f74173f35674fe68b9b51df4e3f94e917353eb8521762af0b"
LAN_POLICY_FIELDS = (PROFILE_FIELDS - {"baseSha256", "blankSha256"}) | LAN_TEMPLATE_FIELDS | set(LAN_BOOT_PINS.values())
LAN_VERBS = ("interfaces", "status", "enter", "accept", "reject", "cancel", "leave", "discard", "discover", "lookup", "send", "reference")
UUID_TEXT = re.compile(r"[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}", re.I | re.ASCII)
SHA_TEXT = re.compile(r"[0-9a-f]{64}", re.I | re.ASCII)
SYSTEM_ID = re.compile(r"[A-Za-z0-9][A-Za-z0-9._-]{0,127}")
DOS_ID = re.compile(r"(?:CON|PRN|AUX|NUL|COM[0-9]|LPT[0-9])(?:\.|$)", re.I | re.ASCII)
MASKS = (
    "cloudos-agent.service", "cloudos-boot-menu.service", "cloudos-runtime.service",
    "ssh.service", "ssh.socket", "sshd.service", "sshd.socket", "ssh@.service", "sshd@.service",
    "live-config.service", "live-tools.service", "debug-shell.service", "getty@tty2.service",
    "serial-getty@.service", "serial-getty@ttyS0.service", "serial-getty@ttyS1.service",
    "vncserver@.service", "x11vnc.service", "tigervncserver@.service",
)
EXCLUDED = (
    "boot", "etc/tci", "etc/sudoers.d", "etc/systemd/system", "etc/ssh", "etc/live",
    "etc/init.d/ssh", "etc/init.d/live-tools", "etc/default/tci-cloudos-boot", "etc/ld.so.preload",
    "etc/udev/rules.d", "etc/polkit-1/rules.d", "etc/X11/Xsession.d/35x11-common_xhost-local",
    "tci", "usr/local", "opt/tci", "usr/sbin/sshd", "usr/bin/ping", "usr/bin/ping4", "usr/bin/ping6",
    "var/lib/tci", "var/lib/cloudos", "var/lib/cloudos-factory-native", "var/lib/live",
    "var/lib/systemd/linger", "var/log", "var/spool/cron/crontabs", "home", "root", "run", "tmp", "dev",
)

SESSION_UNIT = """[Unit]
Description=CloudOS graphical session
After=local-fs.target systemd-logind.service systemd-remount-fs.service
Wants=systemd-logind.service systemd-remount-fs.service
Conflicts=getty@tty2.service

[Service]
User=tci
Group=tci
PAMName=login
Environment=HOME=/home/tci
Environment=XDG_SESSION_TYPE=x11
TTYPath=/dev/tty2
StandardInput=tty-force
StandardOutput=journal
StandardError=journal
ExecStartPre=+/usr/bin/timeout 10s /usr/bin/busybox chvt 2
ExecStart=/usr/bin/startx /usr/bin/openbox-session -- :1 vt2 -keeptty -nolisten tcp -s 0 -dpms
Restart=on-failure
RestartSec=3
TimeoutStopSec=10

[Install]
WantedBy=multi-user.target
"""

READY_UNIT = """[Unit]
Description=CloudOS single-use Windows restore preparation for %i
After=cloudos-gui.service
ConditionPathExists=/etc/tci/factory-native.json

[Service]
Type=simple
UMask=0077
ExecStartPre=/usr/bin/sleep 11
ExecStart=/usr/local/libexec/cloudos-runtime internal-prepare-restore %i
Restart=no
KillMode=mixed
TimeoutStopSec=20

[Install]
WantedBy=multi-user.target
"""

GUI_UNIT = """[Unit]
Description=CloudOS Electron boot selector
Requires=cloudos-gui-session.service
After=cloudos-gui-session.service

[Service]
User=tci
Group=tci
WorkingDirectory=/opt/tci/cloudos/admin-client
Environment=HOME=/home/tci
Environment=DISPLAY=:1
Environment=XAUTHORITY=/home/tci/.Xauthority
Environment=XDG_RUNTIME_DIR=/run/user/1000
Environment=CLOUDOS_UI_MODE=boot-selector
Environment=CLOUDOS_RUNTIME=/usr/local/libexec/cloudos-runtime
Environment=CLOUDOS_RUNTIME_SUDO=1
UnsetEnvironment=ELECTRON_DISABLE_SANDBOX
ExecStartPre=/usr/bin/timeout 35s /bin/sh -c 'until /usr/bin/xset q >/dev/null 2>&1; do /bin/sleep 1; done'
ExecStart=/usr/bin/electron /opt/tci/cloudos/admin-client
StandardOutput=journal
StandardError=journal
Restart=on-failure
RestartSec=3

[Install]
WantedBy=multi-user.target
"""

QA_SERVICE = f"""[Unit]
Description=CloudOS acceptance console (local serial and X11 only)
Requires=cloudos-gui.service
After=cloudos-gui.service
ConditionPathExists=/dev/ttyS1

[Service]
User=tci
Group=tci
SupplementaryGroups=dialout
Environment=HOME=/home/tci
Environment=DISPLAY=:1
Environment=XAUTHORITY=/home/tci/.Xauthority
ExecCondition=/usr/bin/test -c /dev/ttyS1
ExecStart=/{QA_BIN}
Restart=on-failure
RestartSec=3
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=read-only
PrivateTmp=false
DevicePolicy=closed
DeviceAllow=/dev/ttyS1 rw
RestrictAddressFamilies=AF_UNIX
UMask=0077

[Install]
WantedBy=multi-user.target
"""


def digest(path):
    with path.open("rb") as source:
        return hashlib.file_digest(source, "sha256").hexdigest()


def checked_file(path, expected=None):
    if not path.is_file() or path.is_symlink():
        raise ValueError(f"expected a regular file: {path}")
    actual = digest(path)
    if expected is not None and (not SHA_TEXT.fullmatch(expected) or actual != expected.lower()):
        raise ValueError(f"SHA-256 mismatch: {path} ({actual})")
    return actual


def fs_uuid(value):
    if not UUID_TEXT.fullmatch(value) or value.lower() in (
        "00000000-0000-0000-0000-000000000000", "ffffffff-ffff-ffff-ffff-ffffffffffff"
    ):
        raise ValueError(f"invalid UUID: {value!r}")
    return value.lower()


def unique_json(payload):
    def collect(pairs):
        result = {}
        for key, value in pairs:
            if key in result:
                raise ValueError(f"duplicate JSON key: {key}")
            result[key] = value
        return result

    return json.loads(payload.decode("utf-8"), object_pairs_hook=collect)


def profile_system_id(payload):
    data = unique_json(payload)
    if not isinstance(data, dict) or data.keys() != PROFILE_FIELDS or type(data["schemaVersion"]) is not int or data["schemaVersion"] != 1:
        raise ValueError("profile must match factory-native schemaVersion 1")
    if not all(isinstance(value, str) for key, value in data.items() if key != "schemaVersion"):
        raise ValueError("profile values must be strings")
    system_id, name = data["systemId"], data["name"]
    if not SYSTEM_ID.fullmatch(system_id) or DOS_ID.match(system_id) or system_id.endswith("."):
        raise ValueError("invalid profile systemId")
    if not 1 <= len(name) <= 64 or name.strip() != name or any(unicodedata.category(char) in ("Cc", "Cs") for char in name):
        raise ValueError("invalid profile display name")
    if len({fs_uuid(data[key]) for key in ("machineUuid", "diskGuid", "espPartUuid", "cachePartUuid")}) != 4:
        raise ValueError("profile UUIDs must be distinct")
    if not all(SHA_TEXT.fullmatch(data[key]) for key in ("baseSha256", "blankSha256")):
        raise ValueError("invalid profile SHA-256")
    return system_id


def blank_policy_system_id(payload, *, boot_assets=None):
    if not 1 <= len(payload) <= 8192:
        raise ValueError("first-install policy size is invalid")
    data = unique_json(payload)
    if not isinstance(data, dict) or data.keys() != LAN_POLICY_FIELDS:
        raise ValueError("first-install policy must match schemaVersion 1")
    template = [data[key] for key in LAN_TEMPLATE_FIELDS]
    if not all(isinstance(value, str) for value in template) or len({fs_uuid(value) for value in template}) != len(template):
        raise ValueError("first-install template UUIDs must be valid and distinct")
    for filename, field in LAN_BOOT_PINS.items():
        expected = data[field]
        if not isinstance(expected, str) or not re.fullmatch(r"[0-9a-f]{64}", expected):
            raise ValueError(f"invalid first-install {field}")
        if boot_assets is not None and hashlib.sha256(boot_assets[filename]).hexdigest() != expected:
            raise ValueError(f"first-install {field} does not match {filename}")
    target = {key: value for key, value in data.items() if key in PROFILE_FIELDS}
    target.update(baseSha256="1" * 64, blankSha256="2" * 64)
    return profile_system_id(json.dumps(target).encode())


def grub_config(root_uuid):
    root_uuid = fs_uuid(root_uuid)
    return f'''set quiet=1
set superusers=""
set default=0
set timeout=0
set cloud_esp=""
if regexp --set=1:cloud_esp '^\\(([^)]+)\\)/EFI/CloudOS$' "$prefix"; then
    set cloud_esp="(${{cloud_esp}})"
fi
if [ -n "$cloud_esp" ]; then
    set defaultboot_env="${{cloud_esp}}/EFI/CloudOS/defaultboot.env"
    set defaultboot_conf="${{cloud_esp}}/EFI/CloudOS/defaultboot.conf"
    set defaultboot_efi="${{cloud_esp}}/EFI/CloudOS/defaultboot.efi"
    set defaultboot_skip=""
    set skip=""
    if [ -f "$defaultboot_env" ]; then
        if load_env -f "$defaultboot_env" skip; then
            if [ "$skip" = "1" ]; then
                set defaultboot_skip="1"
                set skip=""
                save_env -f "$defaultboot_env" skip
            fi
        fi
    fi
    if [ -z "$defaultboot_skip" ]; then
        if [ -f "$defaultboot_conf" ]; then
            if [ -f "$defaultboot_efi" ]; then
                chainloader "$defaultboot_efi"
                boot
            fi
        fi
    fi
fi
menuentry 'CloudOS GUI' --unrestricted {{
    if search --no-floppy --fs-uuid --set=root {root_uuid}; then
        if linux /{P3_BOOT}/vmlinuz root=UUID={root_uuid} rootfstype=ext4 ro boot=local noresume panic=15 systemd.unit=multi-user.target; then
            initrd /{P3_BOOT}/initrd.img
        fi
    fi
}}
'''


def sudoers(system_id, image_updates=False, *, blank_system_id=None, lan=None):
    policy = 'Defaults env_reset\nDefaults secure_path="/usr/sbin:/usr/bin:/sbin:/bin"\nroot ALL=(ALL:ALL) ALL\n'
    if system_id is not None and blank_system_id is not None:
        raise ValueError("cannot authorize a blank and registered profile together")
    registered_id = system_id if system_id is not None else blank_system_id
    if registered_id is None:
        return policy
    if not SYSTEM_ID.fullmatch(registered_id):
        raise ValueError("non-literal sudo system ID")
    args = f"--system-id {registered_id}"
    commands = ("discover", "maintenance status", "maintenance storage-preview", f"desktop-status {args}", f"desktop-start {args}")
    commands += tuple(f"maintenance systems-{verb}" for verb in ("list", "rename", "default", "delete"))
    first_install = blank_system_id is not None
    commands += tuple(f"maintenance pool-{verb}" for verb in ("inventory", "list", "delete", "rename", "devices", "files", "preview", "add"))
    commands += (
        "maintenance pool-recover", "maintenance pool-inspect", "maintenance pool-deploy-boot", "maintenance factory-rename",
        "maintenance default-boot-status", "maintenance default-boot-set", "maintenance default-boot-clear",
        "maintenance pool-datadisk-list", "maintenance pool-datadisk-create", "maintenance pool-datadisk-bind", "maintenance pool-datadisk-unbind",
        "maintenance pool-win-warm", "maintenance pool-win-check", "maintenance pool-win-start", "maintenance pool-win-return", "maintenance pool-win-slot",
        "maintenance pool-win-mode", "maintenance pool-win-resolve", "maintenance pool-cache-repair",
        "maintenance pool-p3-check", "maintenance pool-p3-start", "maintenance pool-p3-layers", "maintenance pool-p3-rename",
        "maintenance pool-p3-slot", "maintenance pool-p3-mode", "maintenance pool-p3-draft", "maintenance pool-p3-delete",
        "maintenance pool-p3-export", "maintenance pool-p3-update-preview", "maintenance pool-p3-update",
    )
    commands += (f"desktop-mode {args} --mode keep", f"desktop-mode {args} --mode restore --snapshot factory-baseline")
    if first_install or (image_updates if lan is None else lan):
        commands += tuple(f"desktop-lan {verb}" for verb in LAN_VERBS)
    if image_updates or first_install:
        commands += tuple(f"desktop-image {args} --operation {action}" for action in
                          ("update", "resume", "publish", "discard", "persist-publish", "persist-discard", "rollback", "reclaim", "compact-base", "compact-base-rollback"))
        system = registered_id.replace(".", "[.]")
        device, job, token = "media-[0-9a-f]{64}", "[0-9a-f]{32}", "[0-9a-f]{64}"
        filename = r"[A-Za-z0-9][A-Za-z0-9._-]{0\,127}[.]cloudos[.](qcow2|index)"
        commands += (f"desktop-portable-devices {registered_id}",)
        for action, fields in (("list", device), ("export", device), ("preview", f"{device} {filename}"),
                               ("import", f"{device} {filename} {token}"), ("status", job), ("cancel", job)):
            commands += (f"^desktop-portable-{action} {system} {fields}$",)
    return policy + "".join(f"tci ALL=(root) NOPASSWD: /{RUNTIME} {cmd}\n" for cmd in commands)


def under(path, prefix):
    return path == prefix or path.startswith(prefix + "/")


def keep_base_path(path):
    if any(under(path, prefix) for prefix in EXCLUDED):
        return False
    if re.search(r"(?:^|/)(?:guestool|cloudos-agent)(?:[./-]|$)", path, re.IGNORECASE):
        return False
    if re.fullmatch(r"etc/rc[0-6S]\.d/[SK]\d+(?:ssh|live-tools)", path):
        return False
    return path not in ("etc/fstab", "etc/hostname", "etc/hosts", "etc/machine-id", "etc/sudoers", "var/lib/dbus/machine-id")


def base_mode(path, mode):
    if path not in ("usr/bin/sudo", "usr/lib/xorg/Xorg.wrap"):
        mode &= ~(stat.S_ISUID | stat.S_ISGID)
    if under(path, "usr/lib/cloudos-electron"):
        mode &= ~0o022
    return stat.S_IMODE(mode)


def archive_name(name):
    name = name.removeprefix("./")
    if name == ".":
        return name
    if any(part in ("", ".", "..") for part in name.split("/")) or re.match(r"^[A-Za-z]:", name) or "\x00" in name:
        raise ValueError(f"unsafe archive entry: {name!r}")
    return name


def make_info(name, mode, kind=tarfile.REGTYPE, uid=0, gid=0):
    info = tarfile.TarInfo(archive_name(name))
    info.uid, info.gid, info.mode, info.type, info.mtime = uid, gid, stat.S_IMODE(mode), kind, EPOCH
    return info


def add_entries(archive, files, links, directories=None, known=None):
    directories = {} if directories is None else dict(directories)
    known = set() if known is None else known
    for path in (*files, *links, *directories):
        for parent in PurePosixPath(archive_name(path)).parents:
            if parent.as_posix() != ".":
                directories.setdefault(parent.as_posix(), (0o755, 0, 0))
    for path in sorted(directories, key=lambda path: (path.count("/"), path)):
        if path not in known:
            mode, uid, gid = directories[path]
            archive.addfile(make_info(path, mode, tarfile.DIRTYPE, uid, gid))
            known.add(path)
    for path, target in sorted(links.items()):
        info = make_info(path, 0o777, tarfile.SYMTYPE)
        info.linkname = target
        archive.addfile(info)
    for path, (payload, mode) in sorted(files.items()):
        info = make_info(path, mode)
        if isinstance(payload, Path):
            info.size = payload.stat().st_size
            with payload.open("rb") as source:
                archive.addfile(info, source)
        else:
            info.size = len(payload)
            archive.addfile(info, io.BytesIO(payload))


class BlockStream(io.RawIOBase):
    def __init__(self, blocks):
        self.blocks = iter(blocks)
        self.pending = memoryview(b"")

    def readable(self):
        return True

    def readinto(self, buffer):
        remaining = memoryview(buffer)
        while remaining:
            if not self.pending:
                self.pending = memoryview(next(self.blocks, b""))
                if not self.pending:
                    break
            amount = min(len(remaining), len(self.pending))
            remaining[:amount] = self.pending[:amount]
            self.pending = self.pending[amount:]
            remaining = remaining[amount:]
        return len(buffer) - len(remaining)


def copy_base(archive, image, has_xattrs):
    directories, inodes = set(), {}
    for source in image:
        path = archive_name(source.path[1:] or ".")
        if not keep_base_path(path):
            continue
        if has_xattrs(source):
            raise ValueError(f"unhandled extended attributes in retained base entry: {path}")
        info = make_info(path, base_mode(path, source.mode), uid=source.uid, gid=source.gid)
        inode = source.inode.inode_number
        if source.is_dir:
            info.type = tarfile.DIRTYPE
            directories.add(path)
        elif source.is_file and inode in inodes:
            info.type, info.linkname = tarfile.LNKTYPE, inodes[inode]
        elif source.is_file:
            info.size = source.size
            inodes[inode] = path
            with io.BufferedReader(BlockStream(source.iter_bytes()), buffer_size=256 * 1024) as data:
                archive.addfile(info, data)
            continue
        elif source.is_symlink:
            info.type, info.linkname = tarfile.SYMTYPE, source.readlink()
        else:
            raise ValueError(f"unexpected special file in retained base: {path}")
        archive.addfile(info)
    return directories


def as_file(text, mode=0o644):
    return (text.encode("utf-8"), mode)


def check_base(image, release, inputs):
    for path in ("/usr/lib/cloudos-electron/electron", "/usr/bin/startx", "/usr/bin/openbox-session",
                 "/usr/bin/xset", "/usr/bin/efibootmgr", "/usr/lib/systemd/systemd",
                 f"/usr/lib/modules/{release}"):
        if image.root.select(path) is None:
            raise ValueError(f"incomplete GUI root or kernel ABI mismatch: {path}")
    account_files = {}
    for name in ("passwd", "shadow", "group", "gshadow"):
        entry = image.root.select(f"/etc/{name}")
        if not entry or not entry.is_file or entry.uid != 0 or entry.mode & 0o022:
            raise ValueError(f"unsafe account database: /etc/{name}")
        account_files[name] = [line.split(":") for line in entry.read_text().splitlines()]
    for name in ("passwd", "shadow", "group", "gshadow"):
        if len({line[0] for line in account_files[name]}) != len(account_files[name]):
            raise ValueError(f"duplicate account records in /etc/{name}")
    passwd, shadow, group, gshadow = (account_files[name] for name in ("passwd", "shadow", "group", "gshadow"))
    if ([line[0] for line in passwd if line[2] == "0"] != ["root"]
            or [line[0] for line in passwd if line[2] == "1000"] != ["tci"]
            or not any(line[0] == "tci" and line[1:4] == ["x", "1000", "1000"] and line[5] == "/home/tci" for line in passwd)
            or sum(line[0] in ("root", "tci") for line in shadow) != 2
            or any(not line[1].startswith(("!", "*")) for line in shadow)
            or [line[0] for line in group if line[2] == "1000"] != ["tci"]
            or not any(line[0:3] == ["dialout", "x", "20"] for line in group)
            or any({"root", "tci"} & set(line[3].split(",")) for line in group)
            or any("tci" in line[2].split(",") or "tci" in line[3].split(",") for line in gshadow)):
        raise ValueError("expected locked accounts, distinct tci uid/gid 1000 and no supplemental tci membership")
    boot_kernel = image.root.select(f"/boot/vmlinuz-{release}")
    if not boot_kernel or not boot_kernel.is_file or hashlib.sha256(boot_kernel.read_bytes()).hexdigest() != digest(inputs["vmlinuz"]):
        raise ValueError("frozen kernel differs from the one installed in the GUI root")


def client_files(directory):
    files = {f"{CLIENT}/package.json": (directory / "package.json", 0o644)}
    roots = (directory, directory / "out")
    if any(not root.is_dir() or root.is_symlink() or getattr(root, "is_junction", lambda: False)() for root in roots):
        raise ValueError("--client needs a frozen Electron package.json and out/ tree")
    for path in sorted((directory / "out").rglob("*")):
        if path.is_symlink() or getattr(path, "is_junction", lambda: False)():
            raise ValueError(f"unsafe link in Electron input: {path}")
        if not path.is_dir():
            if not path.is_file():
                raise ValueError(f"unexpected Electron input: {path}")
            files[f"{CLIENT}/{path.relative_to(directory).as_posix()}"] = (path, 0o644)
    required = ("package.json", "out/main/index.js", "out/preload/index.js", "out/renderer/index.html")
    for path in required:
        if f"{CLIENT}/{path}" not in files:
            raise ValueError(f"missing Electron client file: {path}")
        checked_file(files[f"{CLIENT}/{path}"][0])
    if json.loads((directory / "package.json").read_bytes()).get("main") != "out/main/index.js":
        raise ValueError("unexpected frozen Electron entry point")
    main = (directory / "out/main/index.js").read_bytes()
    preload = (directory / "out/preload/index.js").read_bytes()
    assets = directory / "out/renderer/assets"
    if not all(token in main for token in (b"factoryBaseline", b"desktop-start", b"boot-selector")) or b"desktop-start" not in preload:
        raise ValueError("frozen client does not implement the factory-aware desktop protocol")
    html = (directory / "out/renderer/index.html").read_text(encoding="utf-8")
    references = re.findall(r'(?:src|href)="\./(assets/[^"?#]+)"', html)
    if not references or not all(f"{CLIENT}/out/renderer/{name}" in files for name in references):
        raise ValueError("Electron renderer asset references are incomplete")
    if not any("启动系统".encode() in asset.read_bytes() and b"factory-baseline" in asset.read_bytes() for asset in assets.glob("*.js")):
        raise ValueError("frozen renderer does not contain the simple desktop boot screen")
    return files


def base_entries(root_uuid, inputs):
    files = {
        "etc/fstab": as_file(f"UUID={root_uuid} / ext4 errors=remount-ro 0 1\n"),
        "etc/hostname": as_file("cloudos\n"),
        "etc/hosts": as_file("127.0.0.1 localhost\n127.0.1.1 cloudos\n::1 localhost ip6-localhost ip6-loopback\n"),
        "etc/machine-id": as_file(""),
        "etc/sudoers": as_file(sudoers(None), 0o440),
        f"{UNITS}/cloudos-gui-session.service": as_file(SESSION_UNIT),
        f"{UNITS}/cloudos-gui.service": as_file(GUI_UNIT),
        f"{UNITS}/cloudos-ready@.service": as_file(READY_UNIT),
        "etc/systemd/logind.conf.d/90-cloudos-gui.conf": as_file("[Login]\nNAutoVTs=0\nReserveVT=0\n"),
        **{f"{P3_BOOT}/{name}": (path, 0o644) for name, path in inputs.items()},
    }
    links = {f"{UNITS}/{name}": "/dev/null" for name in MASKS}
    links.update({f"{WANTS}/{name}.service": f"../{name}.service" for name in ("cloudos-gui-session", "cloudos-gui")})
    links[f"{UNITS}/default.target"] = "/usr/lib/systemd/system/multi-user.target"
    links["var/lib/dbus/machine-id"] = "/etc/machine-id"
    links["usr/sbin/efibootmgr"] = "../bin/efibootmgr"
    directories = {path: (0o755, 0, 0) for path in ("root", "dev", "run", "var/log", "etc/tci", LIBEXEC, "tci/systems")}
    directories.update({"root": (0o700, 0, 0), "home/tci": (0o700, 1000, 1000), "tmp": (0o1777, 0, 0),
                        "var/lib/cloudos-factory-native": (0o700, 0, 0), "var/log/private": (0o700, 0, 0)})
    return files, links, directories


def linux_amd64(payload, name):
    if len(payload) < 64 or payload[:7] != b"\x7fELF\x02\x01\x01" or struct.unpack_from("<HH", payload, 16) not in ((2, 62), (3, 62)):
        raise ValueError(f"{name} must be a Linux amd64 ELF executable")


def qa_entries(binary, logs, unit):
    if binary is None:
        if logs or unit is not None:
            raise ValueError("QA logging and unit require an explicit QA probe")
        return {}
    linux_amd64(binary, QA_NAME)
    if unit is not None:
        supplied = {line.strip() for line in unit.decode().splitlines() if line.strip() and not line.startswith("Description=")}
        approved = set(QA_SERVICE.splitlines()) | {"NoNewPrivileges=true", "ConditionPathIsCharacterDevice=/dev/ttyS1"}
        required = {"User=tci", "Group=tci", "SupplementaryGroups=dialout", "Environment=DISPLAY=:1",
                    "Environment=XAUTHORITY=/home/tci/.Xauthority",
                    f"ExecStart=/{QA_BIN}", "WantedBy=multi-user.target"}
        if not required <= supplied <= approved:
            raise ValueError("unexpected QA unit; the supplied unit must match the fixed probe policy")
    files = {QA_BIN: (binary, 0o755), QA_UNIT: as_file(QA_SERVICE)}
    if logs:
        files[f"{UNITS}/cloudos-gui.service.d/90-qa-logs.conf"] = as_file("[Service]\nEnvironment=ELECTRON_ENABLE_LOGGING=1\n")
        files["etc/systemd/journald.conf.d/90-cloudos-qa.conf"] = as_file("[Journal]\nStorage=persistent\nSystemMaxUse=64M\n")
    return files


def archive_output(path, write):
    with path.open("xb") as target, gzip.GzipFile(filename="", mode="wb", fileobj=target, mtime=EPOCH, compresslevel=1) as packed:
        with tarfile.open(fileobj=packed, mode="w|", bufsize=1024 * 1024, format=tarfile.PAX_FORMAT) as archive:
            write(archive)


def extract_member(iso, member, destination, tar):
    with destination.open("xb") as output:
        subprocess.run([tar, "-xOf", str(iso), member], stdout=output, check=True)
    if destination.stat().st_size == 0:
        raise ValueError(f"empty ISO member: {member}")


def efi_header(data, description):
    if len(data) < 256 or data[:2] != b"MZ":
        raise ValueError(f"not a UEFI image: {description}")
    offset = struct.unpack_from("<I", data, 60)[0]
    if offset + 176 > len(data) or data[offset:offset + 6] != b"PE\0\0\x64\x86":
        raise ValueError(f"not an x64 UEFI image: {description}")
    if struct.unpack_from("<H", data, offset + 92)[0] != 10:
        raise ValueError(f"not a UEFI application: {description}")
    return offset


def check_efi(data, description):
    offset = efi_header(data, description)
    certificate, size = struct.unpack_from("<II", data, offset + 168)
    if not certificate or not size or certificate + size > len(data):
        raise ValueError(f"expected a signed UEFI application: {description}")


def check_factory_efi(data):
    offset = efi_header(data, FACTORY_EFI)
    if (offset < 64 or offset + 264 > len(data) or struct.unpack_from("<H", data, offset + 20)[0] != 240 or
            struct.unpack_from("<H", data, offset + 24)[0] != 0x20b or
            struct.unpack_from("<I", data, offset + 132)[0] != 16 or any(data[offset + 168:offset + 176])):
        raise ValueError("expected unsigned PE32+ factory EFI")
    sections = struct.unpack_from("<H", data, offset + 6)[0]
    entry = struct.unpack_from("<I", data, offset + 40)[0]
    end = offset + 264 + 40 * sections
    if not 1 <= sections <= 96 or end > len(data):
        raise ValueError("invalid factory EFI section table")
    executable = False
    for section in range(offset + 264, end, 40):
        virtual_size, address, size, start = struct.unpack_from("<IIII", data, section + 8)
        flags = struct.unpack_from("<I", data, section + 36)[0]
        if size and (start < end or start + size > len(data)):
            raise ValueError("invalid factory EFI section bounds")
        if flags & 0x20000000 and address <= entry < address + min(virtual_size, size):
            executable = True
    if not entry or not executable:
        raise ValueError("invalid factory EFI entry point")
    required = ("CloudOSFactoryOnce", r"\EFI\CloudOS\FactoryDirect\permit.bin", "SecureBoot")
    if any((name + "\0").encode("utf-16le") not in data for name in required) or "CloudOSDirectLab".encode("utf-16le") in data:
        raise ValueError("wrong factory EFI handoff protocol")


def check_defaultboot_efi(data):
    offset = efi_header(data, DEFAULTBOOT_EFI)
    if (offset < 64 or offset + 264 > len(data) or struct.unpack_from("<H", data, offset + 20)[0] != 240 or
            struct.unpack_from("<H", data, offset + 24)[0] != 0x20b or
            struct.unpack_from("<I", data, offset + 132)[0] != 16 or any(data[offset + 168:offset + 176])):
        raise ValueError("expected unsigned PE32+ default-boot selector EFI")
    sections = struct.unpack_from("<H", data, offset + 6)[0]
    entry = struct.unpack_from("<I", data, offset + 40)[0]
    end = offset + 264 + 40 * sections
    if not 1 <= sections <= 96 or end > len(data):
        raise ValueError("invalid default-boot selector EFI section table")
    executable = False
    for section in range(offset + 264, end, 40):
        virtual_size, address, size, start = struct.unpack_from("<IIII", data, section + 8)
        flags = struct.unpack_from("<I", data, section + 36)[0]
        if size and (start < end or start + size > len(data)):
            raise ValueError("invalid default-boot selector EFI section bounds")
        if flags & 0x20000000 and address <= entry < address + min(virtual_size, size):
            executable = True
    if not entry or not executable:
        raise ValueError("invalid default-boot selector EFI entry point")
    required = ("\\EFI\\CloudOS\\defaultboot.conf", "CloudOS 默认启动", "3 秒内按 Home 键返回 CloudOS")
    if any(name.encode("utf-16le") not in data and name.encode() not in data for name in required):
        raise ValueError("wrong default-boot selector protocol")


def stage_instance_boot(root, manager, cold, pin):
    assets = {}
    for name, source, expected in (("bootmgfw.efi", manager, pin), ("cold.bcd", cold, COLD_BCD_SHA256)):
        if not source.is_file() or source.is_symlink() or not 512 <= source.stat().st_size <= 16 << 20:
            raise ValueError(f"invalid instance boot file: {source}")
        data = source.read_bytes()
        if hashlib.sha256(data).hexdigest() != expected.lower():
            raise ValueError(f"instance boot SHA-256 mismatch: {source}")
        assets[name] = data
    check_efi(assets["bootmgfw.efi"], manager)
    destination = root / "etc/tci/instance-boot"
    destination.mkdir(parents=True, mode=0o700)
    for name, data in assets.items():
        path = destination / name
        with path.open("xb") as stream:
            stream.write(data)
        path.chmod(0o600)
    return pin.lower()


def stage_factory_efi(root):
    firmware = Path(__file__).resolve().parents[2] / "firmware"
    destination = root / FACTORY_EFI
    destination.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory() as directory:
        binary = Path(directory) / destination.name
        subprocess.run(["zig", "build-exe", "fastboot/factory.zig", "uefi/ntfs_source.c", "uefi/layerboot.c",
                        "-I", "uefi", "-target", "x86_64-uefi", "-O", "ReleaseSmall", f"-femit-bin={binary}"],
                       cwd=firmware, check=True, stdout=sys.stderr)
        data = binary.read_bytes()
    check_factory_efi(data)
    pin = hashlib.sha256(data).hexdigest()
    for path, payload in ((destination, data), (root / FACTORY_SUM, (pin + "\n").encode())):
        with path.open("xb") as stream:
            stream.write(payload)
        path.chmod(0o644)
    return pin


def stage_defaultboot_efi(root):
    firmware = Path(__file__).resolve().parents[2] / "firmware"
    destination = root / DEFAULTBOOT_EFI
    destination.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory() as directory:
        binary = Path(directory) / destination.name
        subprocess.run(["zig", "build-exe", "fastboot/defaultboot.zig",
                        "-target", "x86_64-uefi", "-O", "ReleaseSmall", f"-femit-bin={binary}"],
                       cwd=firmware, check=True, stdout=sys.stderr)
        data = binary.read_bytes()
    check_defaultboot_efi(data)
    pin = hashlib.sha256(data).hexdigest()
    for path, payload in ((destination, data), (root / DEFAULTBOOT_SUM, (pin + "\n").encode())):
        with path.open("xb") as stream:
            stream.write(payload)
        path.chmod(0o644)
    return pin


def factory_payload(helper_path, helper):
    binary, receipt = (helper_path.with_name(PurePosixPath(name).name) for name in (FACTORY_EFI, FACTORY_SUM))
    if not any(path.exists() or path.is_symlink() for path in (binary, receipt)):
        return {}
    for path in (binary, receipt):
        if path.is_symlink() or not path.is_file():
            raise ValueError(f"missing or unsafe factory EFI input: {path}")
    data = binary.read_bytes()
    check_factory_efi(data)
    pin = hashlib.sha256(data).hexdigest().encode()
    if receipt.read_bytes() != pin + b"\n" or pin + b"\0" not in helper:
        raise ValueError("factory EFI, receipt and helper SHA-256 must match")
    return {FACTORY_EFI: data, FACTORY_SUM: pin + b"\n"}


def defaultboot_payload(helper_path):
    binary, receipt = (helper_path.with_name(PurePosixPath(name).name) for name in (DEFAULTBOOT_EFI, DEFAULTBOOT_SUM))
    if not any(path.exists() or path.is_symlink() for path in (binary, receipt)):
        return {}
    for path in (binary, receipt):
        if path.is_symlink() or not path.is_file():
            raise ValueError(f"missing or unsafe default-boot selector input: {path}")
    data = binary.read_bytes()
    check_defaultboot_efi(data)
    pin = hashlib.sha256(data).hexdigest().encode()
    if receipt.read_bytes() != pin + b"\n":
        raise ValueError("default-boot selector and receipt SHA-256 must match")
    return {DEFAULTBOOT_EFI: data, DEFAULTBOOT_SUM: pin + b"\n"}


def write_receipt(output, manifest):
    (output / "manifest.json").write_bytes((json.dumps(manifest, sort_keys=True, ensure_ascii=False, indent=2) + "\n").encode())
    paths = sorted(path for path in output.rglob("*") if path.is_file())
    sums = "".join(f"{digest(path)}  {path.relative_to(output).as_posix()}\n" for path in paths)
    (output / "SHA256SUMS").write_bytes(sums.encode("ascii"))


def verify(directory, required=None, *, expected_p3_uuid=None):
    paths = set()
    for line in (directory / "SHA256SUMS").read_text(encoding="ascii").splitlines():
        expected, separator, relative = line.partition("  ")
        if not separator or relative in paths or relative == "." or not re.fullmatch(r"[A-Za-z0-9_./-]+", relative):
            raise ValueError("not a safe SHA256SUMS manifest")
        checked_file(directory / archive_name(relative), expected)
        paths.add(relative)
    if not paths or (required is not None and paths != required):
        raise ValueError("incomplete or unexpected checksum manifest")
    actual = {path.relative_to(directory).as_posix() for path in directory.rglob("*") if path.is_file()}
    if actual != paths | {"SHA256SUMS"}:
        raise ValueError("bundle has files not covered by SHA256SUMS")
    manifest = unique_json((directory / "manifest.json").read_bytes()) if "manifest.json" in paths else {}
    if expected_p3_uuid is not None and (manifest.get("installScope") != "p3-only" or
                                         manifest.get("rootFilesystemUuid") != fs_uuid(expected_p3_uuid)):
        raise ValueError("bundle is not a P3-only update for the expected ext4 filesystem UUID")
    if manifest.get("installScope") == "p3-only":
        if paths != {"manifest.json", UPDATE_ARCHIVE} or (directory / "esp").exists():
            raise ValueError("unexpected external files in P3-only update")
        verify_p3_update(directory / UPDATE_ARCHIVE, manifest)


def p3_file_mode(name):
    if name in (FACTORY_EFI, FACTORY_SUM, DEFAULTBOOT_EFI, DEFAULTBOOT_SUM):
        return 0o644
    if name in (RUNTIME, HELPER, SYSTEMS, *LINUX_HELPERS):
        return 0o755
    if name in ("usr/local/sbin/cloudos-image-authorize", "usr/local/sbin/cloudos-lan-provision"):
        return 0o700
    if name in (PROFILE, LAN_FIRST_INSTALL, f"{LAN_BOOT}/BCD", f"{LAN_BOOT}/bootmgfw.efi"):
        return 0o600
    if name == "etc/sudoers":
        return 0o440
    if name == f"{CLIENT}/package.json" or under(name, f"{CLIENT}/out") and name != f"{CLIENT}/out":
        return 0o644
    raise ValueError(f"archive path outside P3-only scope: {name}")


def verify_p3_update(path, manifest):
    fs_uuid(manifest.get("rootFilesystemUuid", ""))
    fs_uuid(manifest.get("baseRootFilesystemUuid", ""))
    inputs = manifest.get("inputs")
    if not isinstance(inputs, dict) or not {RUNTIME, HELPER, "etc/sudoers"} <= inputs.keys():
        raise ValueError("incomplete P3-only input hashes")
    if any(name in inputs for name in LINUX_HELPERS) and not all(name in inputs for name in LINUX_HELPERS):
        raise ValueError("incomplete Linux boot helper pair")
    if (FACTORY_EFI in inputs) != (FACTORY_SUM in inputs):
        raise ValueError("incomplete factory EFI pair")
    if (DEFAULTBOOT_EFI in inputs) != (DEFAULTBOOT_SUM in inputs):
        raise ValueError("incomplete default-boot selector pair")
    allowed_dirs = set()
    modes = {}
    for name, expected in inputs.items():
        if archive_name(name) != name or not isinstance(expected, str) or not SHA_TEXT.fullmatch(expected):
            raise ValueError("invalid P3-only manifest entry")
        modes[name] = p3_file_mode(name)
        allowed_dirs.update(parent.as_posix() for parent in PurePosixPath(name).parents if parent.as_posix() != ".")
    seen, files = set(), set()
    with tarfile.open(path, "r:gz") as archive:
        for member in archive:
            name = member.name
            if archive_name(name) != name or name in seen or (member.uid, member.gid) != (0, 0):
                raise ValueError(f"invalid P3-only archive member: {name}")
            seen.add(name)
            if member.isdir() and name in allowed_dirs and member.mode == 0o755:
                continue
            if not member.isfile() or modes.get(name) != member.mode:
                raise ValueError(f"archive path or metadata outside P3-only scope: {name}")
            with archive.extractfile(member) as stream:
                if hashlib.file_digest(stream, "sha256").hexdigest() != inputs[name]:
                    raise ValueError(f"P3-only archive member SHA-256 mismatch: {name}")
            files.add(name)
    if files != inputs.keys():
        raise ValueError("missing P3-only archive input")


def build_base(args, output, scratch):
    from PySquashfsImage import SquashFsImage
    from PySquashfsImage.xattr import has_xattrs

    iso_sha = checked_file(args.iso, args.iso_sha256)
    root_sha = checked_file(args.squashfs, args.squashfs_sha256)
    root_uuid = fs_uuid(args.p3_uuid)
    if not re.fullmatch(r"[0-9][0-9.]*-\d+-amd64", args.kernel_release):
        raise ValueError("invalid kernel release")
    client = client_files(args.client)
    client_sha = {name: digest(path) for name, (path, _) in client.items()}
    inputs = {name: scratch / name for name in ("vmlinuz", "initrd.img")}
    for name, path in inputs.items():
        extract_member(args.iso, f"live/{name}", path, args.tar)
    efi = output / ESP
    efi.mkdir(parents=True)
    extract_member(args.iso, "EFI/boot/bootx64.efi", efi / "shimx64.efi", args.tar)
    with SquashFsImage.from_file(str(args.squashfs)) as image:
        check_base(image, args.kernel_release, inputs)
        for source, name in (("/usr/lib/grub/x86_64-efi-signed/grubx64.efi.signed", "grubx64.efi"),
                             ("/usr/lib/shim/mmx64.efi.signed", "mmx64.efi")):
            entry = image.root.select(source)
            if not entry or not entry.is_file:
                raise ValueError(f"missing Debian signed UEFI file: {source}")
            (efi / name).write_bytes(entry.read_bytes())
        for name in ("shimx64.efi", "grubx64.efi", "mmx64.efi"):
            check_efi((efi / name).read_bytes(), name)
        if b"source $cmdpath/grub.cfg\n" not in (efi / "grubx64.efi").read_bytes():
            raise ValueError("signed GRUB has no sibling configuration fallback")
        (efi / "grub.cfg").write_bytes(grub_config(root_uuid).encode())
        files, links, directories = base_entries(root_uuid, inputs)

        def write(archive):
            known = copy_base(archive, image, has_xattrs)
            add_entries(archive, files | client, links, directories, known)

        archive_output(output / ROOT_ARCHIVE, write)
    if any(digest(client[name][0]) != expected for name, expected in client_sha.items()):
        raise ValueError("Electron input changed during the build; use a private frozen copy")
    write_receipt(output, {"type": "base", "rootFilesystemUuid": root_uuid, "kernelRelease": args.kernel_release,
                           "sourceISO": iso_sha, "sourceSquashFS": root_sha, "client": client_sha,
                           "kernel": {name: digest(path) for name, path in inputs.items()}})


def check_image_debug_build(runtime, requested):
    tagged = any(b"cloudos_image_debug" in re.split(rb"[^A-Za-z0-9_]+", flags)
                 for flags in re.findall(rb"\nbuild\t-tags=([^\n]*)", runtime))
    if tagged != requested:
        raise ValueError("debug runtime and --debug-image-actions must match; refusing to mislabel the update")


def has_lan_client(directory):
    entry = (directory / "out/main/index.js").read_bytes()
    preload = (directory / "out/preload/index.js").read_bytes()
    assets = directory / "out/renderer/assets"
    markers = tuple(f"cloudos:desktop-lan-{verb}".encode() for verb in LAN_VERBS)
    return all(marker in entry and marker in preload for marker in markers) and any(
        "局域网同传".encode() in asset.read_bytes() for asset in assets.glob("*.js"))


def build_update(args, output):
    verify(args.base, BASE_FILES)
    base = unique_json((args.base / "manifest.json").read_bytes())
    if base.get("type") != "base":
        raise ValueError("--base must be a frozen base bundle")
    scope = getattr(args, "install_scope", "p3-and-esp")
    target_uuid = getattr(args, "target_p3_uuid", None)
    p3_only = scope == "p3-only"
    if p3_only != (target_uuid is not None):
        raise ValueError("--install-scope p3-only and --target-p3-uuid must be supplied together")
    base_uuid = fs_uuid(base["rootFilesystemUuid"])
    root_uuid = fs_uuid(target_uuid) if p3_only else base_uuid
    blank_policy = getattr(args, "lan_first_install", None)
    lan_client = getattr(args, "lan_client", None)
    boot_manager = getattr(args, "lan_boot_manager", None)
    bcd_template = getattr(args, "lan_bcd_template", None)
    blank = blank_policy is not None
    if blank == (args.profile is not None) or (blank and not all((lan_client, boot_manager, bcd_template))) or (
        not blank and any((lan_client, boot_manager, bcd_template))
    ):
        raise ValueError("choose --profile or the complete LAN first-install policy, boot assets and client")
    inputs = {name: path.read_bytes() for name, path in ((RUNTIME, args.runtime), (HELPER, args.helper))}
    for name in (RUNTIME, HELPER):
        linux_amd64(inputs[name], name)
    if blank:
        inputs[LAN_FIRST_INSTALL] = blank_policy.read_bytes()
        manager, bcd = boot_manager.read_bytes(), bcd_template.read_bytes()
        if not 512 <= len(manager) <= (16 << 20) or not 4096 <= len(bcd) <= (16 << 20) or not bcd.startswith(b"regf"):
            raise ValueError("invalid locally provisioned Windows boot assets")
        system_id = blank_policy_system_id(inputs[LAN_FIRST_INSTALL], boot_assets={"bootmgfw.efi": manager, "BCD": bcd})
        check_efi(manager, "Windows boot manager")
        inputs[f"{LAN_BOOT}/bootmgfw.efi"] = manager
        inputs[f"{LAN_BOOT}/BCD"] = bcd
    else:
        inputs[PROFILE] = args.profile.read_bytes()
        system_id = profile_system_id(inputs[PROFILE])
    files = {path: (payload, 0o755 if path in (RUNTIME, HELPER) else 0o600) for path, payload in inputs.items()}
    for name, data in factory_payload(args.helper, inputs[HELPER]).items():
        inputs[name] = data
        files[name] = (data, p3_file_mode(name))
    for name, data in defaultboot_payload(args.helper).items():
        inputs[name] = data
        files[name] = (data, p3_file_mode(name))
    systems = getattr(args, "systems_helper", None)
    if systems is not None:
        inputs[SYSTEMS] = systems.read_bytes()
        linux_amd64(inputs[SYSTEMS], SYSTEMS)
        files[SYSTEMS] = (inputs[SYSTEMS], 0o755)
    linux_helpers = getattr(args, "linux_helpers", None)
    if linux_helpers is None and systems is not None and b"pool-p3-update-preview" in inputs[RUNTIME]:
        linux_helpers = systems.parent
    if linux_helpers is not None:
        for name in LINUX_HELPERS:
            inputs[name] = (linux_helpers / PurePosixPath(name).name).read_bytes()
            linux_amd64(inputs[name], name)
            files[name] = (inputs[name], 0o755)
    updated_client = getattr(args, "image_client", None)
    debug_actions = getattr(args, "debug_image_actions", False)
    check_image_debug_build(inputs[RUNTIME], debug_actions)
    if debug_actions and not updated_client:
        raise ValueError("debug image actions require the matching image client")
    if blank and (updated_client or debug_actions):
        raise ValueError("blank LAN enrollment must not enable registered image maintenance")
    frozen_client = lan_client if blank else updated_client
    lan_enabled = False
    if frozen_client:
        client = client_files(frozen_client)
        entry = (frozen_client / "out/main/index.js").read_bytes()
        if b"desktop-image" not in entry or b"desktop-image" not in (frozen_client / "out/preload/index.js").read_bytes():
            raise ValueError("image update IPC is absent from the frozen client")
        lan_enabled = has_lan_client(frozen_client)
        if (blank and not lan_enabled) or (lan_enabled and b"desktop-lan" not in inputs[RUNTIME]):
            raise ValueError("LAN packaging requires the matching desktop-lan runtime and IPC")
        for path, (source, mode) in client.items():
            inputs[path] = source.read_bytes()
            files[path] = (inputs[path], mode)
    provision = getattr(args, "lan_provision", None)
    if provision:
        provisioner = "usr/local/sbin/cloudos-lan-provision"
        inputs[provisioner] = provision.read_bytes()
        linux_amd64(inputs[provisioner], provisioner)
        files[provisioner] = (inputs[provisioner], 0o700)
    policy = sudoers(None, blank_system_id=system_id) if blank else sudoers(system_id, image_updates=bool(updated_client), lan=lan_enabled)
    files["etc/sudoers"] = as_file(policy, 0o440)
    probe = args.qa_probe.read_bytes() if args.qa_probe else None
    unit = args.qa_unit.read_bytes() if args.qa_unit else None
    if p3_only and (probe is not None or unit is not None or args.qa_logs):
        raise ValueError("P3-only update does not accept QA units, probes or logging configuration")
    if p3_only:
        inputs["etc/sudoers"] = files["etc/sudoers"][0]
    files.update(qa_entries(probe, args.qa_logs, unit))
    links = {f"{WANTS}/{QA_NAME}.service": f"../{QA_NAME}.service"} if probe else {}
    archive_output(output / UPDATE_ARCHIVE, lambda archive: add_entries(archive, files, links))
    if not p3_only:
        shutil.copytree(args.base / "esp", output / "esp")
    binding = {"installScope": scope, "baseRootFilesystemUuid": base_uuid} if p3_only else {}
    write_receipt(output, {**binding, "type": "image-debug" if debug_actions else "qa" if probe else "lan-first-install" if blank else "product", "rootFilesystemUuid": root_uuid,
                           "baseManifest": digest(args.base / "SHA256SUMS"), "systemId": system_id,
                           "inputs": {path: hashlib.sha256(payload).hexdigest() for path, payload in inputs.items()},
                           "qaProbe": hashlib.sha256(probe).hexdigest() if probe else None, "qaLogs": args.qa_logs})


def publish(destination, build):
    if destination.exists() or destination.is_symlink():
        raise ValueError(f"output already exists (choose a new release directory): {destination}")
    destination.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(prefix=f".{destination.name}-", dir=destination.parent) as temp:
        scratch = Path(temp)
        output = scratch / "release"
        output.mkdir()
        build(output, scratch)
        verify(output)
        if destination.exists() or destination.is_symlink():
            raise ValueError(f"output appeared during build: {destination}")
        output.rename(destination)


def main(argv=None):
    parser = argparse.ArgumentParser(description="Build CloudOS ext4-root file payloads; never mount or modify disks.")
    commands = parser.add_subparsers(dest="command", required=True)
    stage = commands.add_parser("stage-factory-efi", help="build the unsigned factory application and print its SHA-256")
    stage.add_argument("--root", type=Path, required=True)
    defaultboot = commands.add_parser("stage-defaultboot-efi", help="build the unsigned default-boot selector and print its SHA-256")
    defaultboot.add_argument("--root", type=Path, required=True)
    instance = commands.add_parser("stage-instance-boot", help="stage operator-provided Windows boot assets")
    for name in ("root", "manager", "cold"):
        instance.add_argument(f"--{name}", type=Path, required=True)
    instance.add_argument("--sha256", required=True)
    base = commands.add_parser("base", help="freeze a full GUI P3 tar and its private ESP files")
    for name in ("iso", "squashfs", "client", "out"):
        base.add_argument(f"--{name}", type=Path, required=True)
    for name in ("iso-sha256", "squashfs-sha256", "p3-uuid", "kernel-release"):
        base.add_argument(f"--{name}", required=True)
    base.add_argument("--tar", default="tar", help="tar implementation with ISO9660 support (bsdtar or Windows tar.exe)")
    update = commands.add_parser("package", help="package the frozen factory inputs as a small P3 update")
    for name in ("base", "runtime", "helper", "out"):
        update.add_argument(f"--{name}", type=Path, required=True)
    enrollment = update.add_mutually_exclusive_group(required=True)
    enrollment.add_argument("--profile", type=Path, help="factory registration for an existing desktop")
    enrollment.add_argument("--lan-first-install", type=Path, help="local target enrollment policy for a blank Windows cache")
    update.add_argument("--lan-client", type=Path, help="frozen Electron LAN client for a blank receiver")
    update.add_argument("--lan-boot-manager", type=Path, help="trusted local Windows bootmgfw.efi for first install")
    update.add_argument("--lan-bcd-template", type=Path, help="trusted local BCD template for first install")
    update.add_argument("--lan-provision", type=Path, help="root-only Linux amd64 tool for local first-install provisioning")
    update.add_argument("--install-scope", choices=("p3-and-esp", "p3-only"), default="p3-and-esp")
    update.add_argument("--target-p3-uuid", help="observed ext4 filesystem UUID; required with --install-scope p3-only")
    update.add_argument("--qa-probe", type=Path)
    update.add_argument("--qa-unit", type=Path)
    update.add_argument("--qa-logs", action="store_true")
    update.add_argument("--image-client", type=Path, help="build with the incremental baseline Electron bundle")
    update.add_argument("--systems-helper", type=Path, help="include the installed system catalog helper for the maintenance GUI")
    update.add_argument("--linux-helpers", type=Path, help="directory containing cloudos-linux-root and cloudos-linux-shutdown")
    update.add_argument("--image-authorizer", type=Path, help=argparse.SUPPRESS)
    update.add_argument("--debug-image-actions", action="store_true", help="label a cloudos_image_debug runtime as a non-production image update")
    verify_parser = commands.add_parser("verify", help="verify every SHA-256 in a release directory")
    verify_parser.add_argument("directory", type=Path)
    verify_parser.add_argument("--expected-p3-uuid", help="require a P3-only update bound to this observed ext4 UUID")
    args = parser.parse_args(argv)
    try:
        if args.command == "stage-instance-boot":
            print(stage_instance_boot(args.root, args.manager, args.cold, args.sha256))
            return 0
        if args.command == "stage-factory-efi":
            print(stage_factory_efi(args.root))
            return 0
        if args.command == "stage-defaultboot-efi":
            print(stage_defaultboot_efi(args.root))
            return 0
        if args.command == "base":
            publish(args.out, lambda output, scratch: build_base(args, output, scratch))
        elif args.command == "package":
            publish(args.out, lambda output, _: build_update(args, output))
        else:
            verify(args.directory, expected_p3_uuid=args.expected_p3_uuid)
            print(f"Verified SHA-256: {args.directory}")
            return 0
        print(f"Built and verified: {args.out}")
        return 0
    except (ImportError, OSError, ValueError, tarfile.TarError, subprocess.CalledProcessError) as error:
        print(f"gui-native-media: {error}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
