"""End-to-end disposable QEMU Linux acceptance for Two-Slot (V0/V1), Draft Mode, LoopExt4Merger,
atomic kernel/initrd switching, portable QCOW2 export/incremental apply, personal data disk persistence
across restore resets, V0 rollback, OS delete safety, and offline e2fsck."""

import argparse
import contextlib
import ctypes
import gzip
import json
import os
from pathlib import Path
import re
import shutil
import struct
import subprocess
import tempfile
import uuid
import zlib

from landist_private_lan import newc

HERE = Path(__file__).resolve().parent
REPO = HERE.parents[1]
CORE = REPO / 'cloudos/core'
DESKTOP = REPO / '.tmp/linux-desktops/debian'
TOOLS = REPO / '.tmp/layerboot-tools'
QEMU = TOOLS / 'qemu-2025/qemu-system-x86_64.exe'


@contextlib.contextmanager
def deny_writers(disk: Path):
    from ctypes import wintypes

    api = ctypes.WinDLL('kernel32', use_last_error=True)
    open_file = api.CreateFileW
    open_file.argtypes = (
        wintypes.LPCWSTR,
        wintypes.DWORD,
        wintypes.DWORD,
        ctypes.c_void_p,
        wintypes.DWORD,
        wintypes.DWORD,
        wintypes.HANDLE,
    )
    open_file.restype = wintypes.HANDLE
    api.CloseHandle.argtypes = (wintypes.HANDLE,)
    handle = open_file(str(disk), 0x80000000, 1, None, 3, 0x80, None)
    if handle == ctypes.c_void_p(-1).value:
        raise ctypes.WinError(ctypes.get_last_error())
    try:
        yield
    finally:
        api.CloseHandle(handle)


def create_pool_gpt_disk(path: Path, esp_uuid: str, part_uuid: str, size_bytes: int = 1536 << 20) -> None:
    esp_start = 2048
    esp_sectors = (16 << 20) // 512
    pool_start = esp_start + esp_sectors
    last = size_bytes // 512 - 1
    pool_end = last - 2048

    entries = bytearray(128 * 128)
    for idx, (type_guid, part_guid, first, end) in enumerate(
        [
            ('c12a7328-f81f-11d2-ba4b-00a0c93ec93b', esp_uuid, esp_start, pool_start - 1),
            ('0fc63daf-8483-4772-8e79-3d69d8477de4', part_uuid, pool_start, pool_end),
        ]
    ):
        struct.pack_into(
            '<16s16sQQQ',
            entries,
            idx * 128,
            uuid.UUID(type_guid).bytes_le,
            uuid.UUID(part_guid).bytes_le,
            first,
            end,
            0,
        )

    disk_id = uuid.uuid4().bytes_le
    with path.open('xb') as disk:
        subprocess.run(['fsutil', 'sparse', 'setflag', str(path)], check=True, capture_output=True)
        disk.truncate(size_bytes)
        disk.seek(450)
        disk.write(b'\xee\xff\xff\xff' + struct.pack('<II', 1, last))
        disk.seek(510)
        disk.write(b'\x55\xaa')
        for pos, backup, table in ((1, last, 2), (last, 1, last - 32)):
            header = bytearray(
                struct.pack(
                    '<8s4I4Q16sQ3I',
                    b'EFI PART',
                    65536,
                    92,
                    0,
                    0,
                    pos,
                    backup,
                    34,
                    last - 33,
                    disk_id,
                    table,
                    128,
                    128,
                    zlib.crc32(entries),
                )
            )
            struct.pack_into('<I', header, 16, zlib.crc32(header))
            disk.seek(pos * 512)
            disk.write(header)
            disk.seek(table * 512)
            disk.write(entries)


def build_go_binaries(work: Path) -> tuple[Path, Path, Path]:
    env = {
        **os.environ,
        'GOWORK': 'off',
        'GOOS': 'linux',
        'GOARCH': 'amd64',
        'CGO_ENABLED': '0',
    }
    root_bin = work / 'cloudos-linux-root'
    shut_bin = work / 'cloudos-linux-shutdown'
    driver_bin = work / 'pool-driver'

    subprocess.run(
        ['go', 'build', '-o', str(root_bin), './cmd/cloudos-linux-root'],
        cwd=CORE,
        env=env,
        check=True,
        timeout=90,
    )
    subprocess.run(
        ['go', 'build', '-o', str(shut_bin), './cmd/cloudos-linux-shutdown'],
        cwd=CORE,
        env=env,
        check=True,
        timeout=90,
    )

    virtual_main = CORE / 'cmd/qa-multios-pool-driver/main.go'
    src_text = (HERE / 'testdata/multios_linux_pool_driver.go').read_text(encoding='utf-8')
    src_no_tag = src_text.replace('//go:build ignore\n', '', 1)
    real_src = work / 'driver_main.go'
    real_src.write_text(src_no_tag, encoding='utf-8')
    overlay_path = work / 'driver_overlay.json'
    overlay_path.write_text(json.dumps({'Replace': {str(virtual_main): str(real_src)}}), encoding='utf-8')
    subprocess.run(
        ['go', 'build', '-overlay', str(overlay_path), '-o', str(driver_bin), './cmd/qa-multios-pool-driver'],
        cwd=CORE,
        env=env,
        check=True,
        timeout=90,
    )
    return root_bin, shut_bin, driver_bin


def build_initrds(work: Path, root_bin: Path, shut_bin: Path) -> tuple[Path, Path]:
    v0_initrd = work / 'v0.initrd'
    subprocess.run(
        [
            'go',
            'run',
            './cmd/cloudos-linuximage',
            'initrd',
            '--source',
            str(DESKTOP / 'initrd'),
            '--helper',
            str(root_bin),
            '--shutdown',
            str(shut_bin),
            '--out',
            str(v0_initrd),
        ],
        cwd=CORE,
        env={**os.environ, 'GOWORK': 'off'},
        check=True,
        timeout=90,
    )
    v1_initrd = work / 'v1.initrd'
    with v1_initrd.open('wb') as out, v0_initrd.open('rb') as src:
        shutil.copyfileobj(src, out)
        out.write(bytes(-out.tell() % 4))
        out.write(gzip.compress(newc([('cloudos-initrd-v1-marker', 0o100644, b'V1_INITRD_R2\n')]), compresslevel=1))
    return v0_initrd, v1_initrd


MAINT_INIT = b'''#!/bin/sh
set -eu
export PATH=/usr/sbin:/usr/bin:/sbin:/bin
mkdir -p /dev /sys /proc /tools
mount -t devtmpfs devtmpfs /dev
exec </dev/null >/dev/ttyS0 2>&1
trap 'echo QA_MAINT_FAILED; busybox poweroff -f' EXIT
mount -t sysfs sysfs /sys
mount -t proc proc /proc
for module in virtio_pci virtio_blk ext4 loop overlay; do modprobe "$module" || true; done
for attempt in $(busybox seq 1 30); do [ -b /dev/vdb2 ] && break; sleep 1; done
test "$(cat /sys/block/vda/ro)" = 1
mount -t ext4 -o ro,noload,nodev,nosuid /dev/vda /tools
for dir in dev proc sys; do mount --bind /$dir /tools/$dir; done
mount -t tmpfs -o size=1024m tmpfs /tools/run
mount -t tmpfs -o size=512m tmpfs /tools/tmp
cp /maint.sh /tools/run/maint.sh
cp /pool-driver /tools/run/pool-driver
if [ -f /busybox.static ]; then cp /busybox.static /tools/run/busybox.static; fi
if [ -b /dev/vdc ]; then
    busybox tar -xf /dev/vdc -C /tools/run
fi
busybox chroot /tools /bin/bash /run/maint.sh
sync
trap - EXIT
echo QA_MAINT_OK
busybox poweroff -f
'''


GUEST_QA_INIT = r'''#!/bin/busybox sh
set -eu
bb() { /bin/busybox "$@"; }
bb mountpoint -q /proc || bb mount -t proc proc /proc
bb mountpoint -q /sys || bb mount -t sysfs sysfs /sys
bb mountpoint -q /dev || bb mount -t devtmpfs devtmpfs /dev
exec </dev/null >/dev/ttyS0 2>&1

CMDLINE="$(bb cat /proc/cmdline)"
PHASE=""
for tok in $CMDLINE; do
    case "$tok" in
        qa.phase=*) PHASE="${tok#qa.phase=}" ;;
    esac
done
echo "QA_GUEST_START phase=$PHASE"
echo "QA_INSTANCE_MARKER=$(bb tr '\n' ',' </run/cloudos-instance)"
MOUNTINFO="$(bb cat /proc/self/mountinfo)"

case "$PHASE" in
    draft)
        echo "$MOUNTINFO" | bb grep -q '/draft/upper' || { echo "ERR: draft upper not mounted"; exit 1; }
        echo "$MOUNTINFO" | bb grep -q '/mnt/cloudos-data ' || { echo "ERR: personal data disk not mounted"; exit 1; }
        bb test -f /etc/remove-in-v1.txt
        bb test "$(bb cat /etc/os-release-qa)" = "DISTRO=Debian-A-V0"
        echo "V1_REV=2" >/etc/v1-version
        bb rm -f /etc/remove-in-v1.txt
        bb rm -rf /etc/conf.d
        bb mkdir -p /etc/conf.d
        echo "NEW_CONF" >/etc/conf.d/new.conf
        bb ln -sf v1-version /etc/v1-link
        echo "#!/bin/sh" >/usr/bin/v1-suid
        bb chmod 4755 /usr/bin/v1-suid
        echo "PERSONAL_DATA_V1" >/mnt/cloudos-data/notes.txt
        echo "QA_DRAFT_MUTATIONS_OK"
        ;;
    v1_restore_1)
        bb grep -q 'slot=v1' /run/cloudos-instance
        bb grep -q 'mode=restore' /run/cloudos-instance
        bb test -f /etc/v1-version && bb test "$(bb cat /etc/v1-version)" = "V1_REV=2"
        bb test ! -e /etc/remove-in-v1.txt
        bb test ! -e /etc/conf.d/old.conf
        bb test "$(bb cat /etc/conf.d/new.conf)" = "NEW_CONF"
        bb test "$(bb readlink /etc/v1-link)" = "v1-version"
        bb test "$(bb stat -c '%a' /usr/bin/v1-suid)" = "4755"
        bb grep -q 'PERSONAL_DATA_V1' /mnt/cloudos-data/notes.txt
        echo "RESTORE_SESSION_1_PERSISTED" >>/mnt/cloudos-data/notes.txt
        echo "EPHEMERAL_SHOULD_VANISH" >/etc/ephemeral.txt
        echo "QA_V1_RESTORE_1_OK"
        ;;
    v1_restore_2)
        bb test ! -e /etc/ephemeral.txt
        bb test -f /etc/v1-version
        bb grep -q 'PERSONAL_DATA_V1' /mnt/cloudos-data/notes.txt
        bb grep -q 'RESTORE_SESSION_1_PERSISTED' /mnt/cloudos-data/notes.txt
        echo "QA_V1_RESTORE_2_OK"
        ;;
    v0_rollback)
        bb grep -q 'slot=v0' /run/cloudos-instance
        bb test ! -e /etc/v1-version
        bb test -f /etc/remove-in-v1.txt && bb test "$(bb cat /etc/remove-in-v1.txt)" = "REMOVE_ME"
        bb test -f /etc/conf.d/old.conf && bb test "$(bb cat /etc/conf.d/old.conf)" = "OLD_CONF"
        bb grep -q 'RESTORE_SESSION_1_PERSISTED' /mnt/cloudos-data/notes.txt
        echo "QA_V0_ROLLBACK_OK"
        ;;
    *)
        echo "ERR: unknown phase $PHASE"
        exit 1
        ;;
esac

bb sync
bb mount --move /dev /run/initramfs/dev
bb mount --move /proc /run/initramfs/proc
bb mount --move /sys /run/initramfs/sys
cd /run/initramfs
bb pivot_root . oldroot
exec /oldroot/bin/busybox chroot . /shutdown poweroff <dev/null >dev/ttyS0 2>&1
'''


def run_maint(
    work: Path,
    evidence: Path,
    name: str,
    pool_disk: Path,
    driver_bin: Path,
    script: str,
    payload_tar: Path | None = None,
    busybox_static: Path | None = None,
) -> str:
    initrd_path = work / f'{name}.initrd'
    entries = [
        ('maint-init', 0o100755, MAINT_INIT),
        ('maint.sh', 0o100755, script.encode('utf-8')),
        ('pool-driver', 0o100755, driver_bin.read_bytes()),
    ]
    if busybox_static is not None:
        entries.append(('busybox.static', 0o100755, busybox_static.read_bytes()))
    with initrd_path.open('wb') as out, (DESKTOP / 'initrd').open('rb') as orig:
        shutil.copyfileobj(orig, out)
        out.write(bytes(-out.tell() % 4))
        out.write(gzip.compress(newc(entries), compresslevel=1))

    tools_block = {
        'driver': 'raw',
        'node-name': 'tools',
        'read-only': True,
        'file': {'driver': 'file', 'filename': str((DESKTOP / 'root.ext4').resolve()), 'read-only': True},
    }
    cmd = [
        QEMU,
        '-no-user-config',
        '-nodefaults',
        '-machine',
        'q35,accel=tcg',
        '-cpu',
        'max',
        '-m',
        '2048',
        '-smp',
        '2',
        '-nic',
        'none',
        '-display',
        'none',
        '-monitor',
        'none',
        '-no-reboot',
        '-serial',
        'stdio',
        '-kernel',
        DESKTOP / 'kernel',
        '-initrd',
        initrd_path,
        '-append',
        'rdinit=/maint-init console=ttyS0 panic=1 quiet',
        '-blockdev',
        json.dumps(tools_block),
        '-device',
        'virtio-blk-pci,drive=tools',
        '-drive',
        f'if=virtio,format=raw,file={pool_disk}',
    ]
    if payload_tar is not None:
        cmd.extend(['-drive', f'if=virtio,format=raw,readonly=on,file={payload_tar}'])

    with deny_writers(DESKTOP / 'root.ext4'):
        res = subprocess.run(cmd, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, timeout=150, check=True)
    text = res.stdout.decode('utf-8', errors='replace')
    (evidence / f'{name}.log').write_text(text, encoding='utf-8')
    if 'QA_MAINT_OK' not in text or 'QA_MAINT_FAILED' in text:
        raise RuntimeError(f'{name} failed:\n{text}')
    return text


def run_guest_boot(
    evidence: Path,
    name: str,
    pool_disk: Path,
    kernel_path: Path,
    initrd_path: Path,
    part_uuid: str,
    inst_id: str,
    slot: str,
    mode: str,
    phase: str,
    expect_marker: str,
) -> str:
    cmdline = (
        f'boot=cloudos root=cloudos cloudos.host={part_uuid} cloudos.instance={inst_id} '
        f'cloudos.slot={slot} cloudos.mode={mode} qa.phase={phase} init=/sbin/qa-init '
        f'console=ttyS0 panic=1 quiet'
    )
    cmd = [
        QEMU,
        '-no-user-config',
        '-nodefaults',
        '-machine',
        'q35,accel=tcg',
        '-cpu',
        'max',
        '-m',
        '1024',
        '-smp',
        '2',
        '-nic',
        'none',
        '-display',
        'none',
        '-monitor',
        'none',
        '-no-reboot',
        '-serial',
        'stdio',
        '-kernel',
        kernel_path,
        '-initrd',
        initrd_path,
        '-append',
        cmdline,
        '-drive',
        f'if=virtio,format=raw,file={pool_disk}',
    ]
    res = subprocess.run(cmd, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, timeout=120, check=True)
    text = res.stdout.decode('utf-8', errors='replace')
    (evidence / f'{name}.log').write_text(text, encoding='utf-8')
    if expect_marker not in text or 'CLOUDOS_SHUTDOWN_CLEAN poweroff' not in text or 'CLOUDOS_SHUTDOWN_REFUSED' in text:
        raise RuntimeError(f'{name} guest boot failed:\n{text}')
    return text


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        '--evidence',
        type=Path,
        default=REPO / '.tmp/multios-stage6-evidence/linux-twoslot-datadisk',
    )
    args = parser.parse_args()
    evidence = args.evidence.resolve()
    if evidence.exists():
        shutil.rmtree(evidence)
    evidence.mkdir(parents=True)

    fixture = next(Path(tempfile.gettempdir()).glob('cloudos-userdisk-fixture-*'))
    bb_apk = next((fixture / 'apk').glob('busybox-static-*.apk'))

    with tempfile.TemporaryDirectory(prefix='multios-linux-qa-') as tmp:
        work = Path(tmp)
        import tarfile

        busybox_static = work / 'busybox.static'
        with tarfile.open(bb_apk, 'r:gz') as apk:
            busybox_static.write_bytes(apk.extractfile('bin/busybox.static').read())
        esp_uuid = str(uuid.uuid4())
        part_uuid = str(uuid.uuid4())
        fs_uuid = str(uuid.uuid4())
        if part_uuid == fs_uuid:
            fs_uuid = str(uuid.uuid4())

        pool_disk = work / 'pool.raw'
        create_pool_gpt_disk(pool_disk, esp_uuid, part_uuid)

        root_bin, shut_bin, driver_bin = build_go_binaries(work)
        v0_initrd, v1_initrd = build_initrds(work, root_bin, shut_bin)

        import tarfile

        payload_tar = work / 'boot-assets.tar'
        qa_init_file = work / 'qa-init'
        qa_init_file.write_bytes(GUEST_QA_INIT.encode('utf-8'))
        pool_v0_kernel = work / 'pool-v0.kernel'
        pool_v0_initrd = work / 'pool-v0.initrd'
        pool_v1_kernel = work / 'pool-v1.kernel'
        pool_v1_initrd = work / 'pool-v1.initrd'
        pool_v0_kernel.write_bytes(b'CLOUDOS_QA_V0_KERNEL\n' + (b'\x90' * (256 << 10)))
        pool_v0_initrd.write_bytes(b'CLOUDOS_QA_V0_INITRD\n' + (b'\x41' * (256 << 10)))
        pool_v1_kernel.write_bytes(b'CLOUDOS_QA_V1_KERNEL_R2\n' + (b'\x90' * (256 << 10)))
        pool_v1_initrd.write_bytes(b'CLOUDOS_QA_V1_INITRD_R2\n' + (b'\x42' * (256 << 10)))
        with tarfile.open(payload_tar, 'w') as tf:
            tf.add(pool_v0_kernel, arcname='v0.kernel')
            tf.add(pool_v0_initrd, arcname='v0.initrd')
            tf.add(pool_v1_kernel, arcname='v1.kernel')
            tf.add(pool_v1_initrd, arcname='v1.initrd')
            tf.add(qa_init_file, arcname='qa-init')

        # Boot 0: Format /dev/vdb2 ext4 pool, create two real 24 MiB ext4 root images, import, bind datadisk, arm draft.
        seed_script = f'''#!/bin/bash
set -euo pipefail
mkfs.ext4 -q -F -U {fs_uuid} /dev/vdb2
mkdir -p /run/pool
mount -t ext4 /dev/vdb2 /run/pool

build_root() {{
    local img="$1" label="$2" extra="$3"
    truncate -s 24M "$img"
    mkfs.ext4 -q -F "$img"
    mkdir -p /tmp/mnt
    mount -t ext4 -o loop "$img" /tmp/mnt
    mkdir -p /tmp/mnt/bin /tmp/mnt/sbin /tmp/mnt/usr/bin /tmp/mnt/etc/conf.d /tmp/mnt/proc /tmp/mnt/sys /tmp/mnt/dev /tmp/mnt/mnt
    mkdir -m 0700 -p /tmp/mnt/run/initramfs
    cp /run/busybox.static /tmp/mnt/bin/busybox
    chmod 0755 /tmp/mnt/bin/busybox
    ln -sf busybox /tmp/mnt/bin/sh
    cp /run/qa-init /tmp/mnt/sbin/qa-init
    chmod 0755 /tmp/mnt/sbin/qa-init
    echo "DISTRO=$label" >/tmp/mnt/etc/os-release-qa
    if [ "$extra" = "yes" ]; then
        echo "REMOVE_ME" >/tmp/mnt/etc/remove-in-v1.txt
        echo "OLD_CONF" >/tmp/mnt/etc/conf.d/old.conf
        ln -sf os-release-qa /tmp/mnt/etc/v0-link
        echo "#!/bin/sh" >/tmp/mnt/usr/bin/v0-suid
        chmod 4755 /tmp/mnt/usr/bin/v0-suid
    fi
    chmod 0755 /tmp/mnt
    sync
    umount /tmp/mnt
    e2fsck -fn "$img"
}}

build_root /tmp/rootA.ext4 "Debian-A-V0" "yes"
build_root /tmp/rootB.ext4 "Ubuntu-B-V0" "no"

/run/pool-driver seed /run/pool {part_uuid} {fs_uuid} /run/v0.kernel /run/v0.initrd /tmp/rootA.ext4 /tmp/rootB.ext4
echo "QA_STATE_JSON=$(tr -d '\\n' </run/pool/qa-state.json)"
sync
umount /run/pool
'''
        log0 = run_maint(work, evidence, '00-seed-pool', pool_disk, driver_bin, seed_script, payload_tar, busybox_static)
        m = re.search(r'QA_STATE_JSON=(\{.*\})', log0)
        if not m:
            raise RuntimeError('missing QA_STATE_JSON in 00-seed-pool')
        state = json.loads(m.group(1))
        inst_a = state['instA']

        # Boot 1: Armed Draft Boot via production cloudos-linux-root & cloudos-linux-shutdown.
        run_guest_boot(
            evidence,
            '01-draft-boot',
            pool_disk,
            DESKTOP / 'kernel',
            v0_initrd,
            part_uuid,
            inst_a,
            'v0',
            'persist',
            'draft',
            'QA_DRAFT_MUTATIONS_OK',
        )

        # Boot 2: Publish Draft -> V1 (r2) via real LoopExt4Merger + Export portable QCOW2 + Incremental apply test.
        publish_script = '''#!/bin/bash
set -euo pipefail
mkdir -p /run/pool
mount -t ext4 /dev/vdb2 /run/pool
/run/pool-driver publish-v1 /run/pool /run/v1.kernel /run/v1.initrd
echo "QA_PUBLISHED_STATE=$(tr -d '\\n' </run/pool/qa-state.json)"
sync
umount /run/pool
'''
        log2 = run_maint(work, evidence, '02-publish-v1', pool_disk, driver_bin, publish_script, payload_tar)
        if 'DRIVER_PUBLISH_V1_OK' not in log2:
            raise RuntimeError('missing DRIVER_PUBLISH_V1_OK')
        m2 = re.search(r'QA_PUBLISHED_STATE=(\{.*\})', log2)
        if m2:
            state = json.loads(m2.group(1))

        # Boot 3: First V1 Restore Boot (verifies merged V1 contents, whiteouts, opaque dir, setuid, symlink, personal data disk).
        run_guest_boot(
            evidence,
            '03-boot-v1-restore-1',
            pool_disk,
            DESKTOP / 'kernel',
            v1_initrd,
            part_uuid,
            inst_a,
            'v1',
            'restore',
            'v1_restore_1',
            'QA_V1_RESTORE_1_OK',
        )

        # Boot 4: Second V1 Restore Boot (verifies / ephemeral reset while /mnt/cloudos-data persisted).
        run_guest_boot(
            evidence,
            '04-boot-v1-restore-2',
            pool_disk,
            DESKTOP / 'kernel',
            v1_initrd,
            part_uuid,
            inst_a,
            'v1',
            'restore',
            'v1_restore_2',
            'QA_V1_RESTORE_2_OK',
        )

        # Boot 5a: SelectSlot("v0") without deleting V1, then Boot 5b: Boot V0 Restore verifying rollback + personal data disk.
        select_v0_script = '''#!/bin/bash
set -euo pipefail
mkdir -p /run/pool
mount -t ext4 /dev/vdb2 /run/pool
/run/pool-driver select-slot /run/pool v0
sync
umount /run/pool
'''
        log5a = run_maint(work, evidence, '05a-select-v0', pool_disk, driver_bin, select_v0_script)
        if 'DRIVER_SELECT_SLOT_OK slot=v0 v1Preserved=true' not in log5a:
            raise RuntimeError('SelectSlot(v0) failed')

        run_guest_boot(
            evidence,
            '05b-boot-v0-rollback',
            pool_disk,
            DESKTOP / 'kernel',
            v0_initrd,
            part_uuid,
            inst_a,
            'v0',
            'restore',
            'v0_rollback',
            'QA_V0_ROLLBACK_OK',
        )

        # Boot 6: Delete instA -> verify personal data disk & user files & sibling instB survive + offline e2fsck -fn!
        delete_and_fsck_script = f'''#!/bin/bash
set -euo pipefail
mkdir -p /run/pool /tmp/data-verify
mount -t ext4 /dev/vdb2 /run/pool
/run/pool-driver delete-and-verify /run/pool
mount -t ext4 -o ro,loop "/run/pool/cloudos-userdata/{state['dataDiskId']}.ext4" /tmp/data-verify
grep -q 'PERSONAL_DATA_V1' /tmp/data-verify/notes.txt
grep -q 'RESTORE_SESSION_1_PERSISTED' /tmp/data-verify/notes.txt
umount /tmp/data-verify
e2fsck -fn "/run/pool/cloudos-userdata/{state['dataDiskId']}.ext4"
e2fsck -fn "/run/pool/cloudos-linux/{state['instB']}/v0/root.ext4"
sync
umount /run/pool
e2fsck -fn /dev/vdb2
echo "QA_OFFLINE_FSCK_CLEAN"
'''
        log6 = run_maint(work, evidence, '06-delete-and-offline-fsck', pool_disk, driver_bin, delete_and_fsck_script)
        if 'DRIVER_DELETE_VERIFY_OK' not in log6 or 'QA_OFFLINE_FSCK_CLEAN' not in log6:
            raise RuntimeError('delete safety or offline e2fsck failed')

        summary = {
            'partUuid': part_uuid,
            'fsUuid': fs_uuid,
            'instA': state['instA'],
            'instB': state['instB'],
            'dataDiskId': state['dataDiskId'],
            'v0RootSha256': state['v0RootSha256'],
            'v1RootSha256': state.get('v1RootSha256', ''),
            'steps': {
                '00-seed-pool': 'PASS',
                '01-draft-boot': 'PASS (CLOUDOS_SHUTDOWN_CLEAN)',
                '02-publish-v1-and-portable-qcow2': 'PASS (LoopExt4Merger + AtomicBootCheck + IncrementalRx)',
                '03-boot-v1-restore-1': 'PASS (CLOUDOS_SHUTDOWN_CLEAN)',
                '04-boot-v1-restore-2': 'PASS (ephemeral / reset, /mnt/cloudos-data persisted)',
                '05-rollback-v0-preserve-v1': 'PASS (CLOUDOS_SHUTDOWN_CLEAN)',
                '06-delete-os-preserve-datadisk-and-offline-fsck': 'PASS (e2fsck -fn 0 errors)',
            },
        }
        (evidence / 'verified.json').write_text(json.dumps(summary, indent=2) + '\n', encoding='utf-8')
        print('PASS:', json.dumps(summary))


if __name__ == '__main__':
    main()
