"""Verify two unlisted Windows instance load options (Boot7E01 & Boot7E02) alternating via BootNext on one disposable GPT disk and returning cleanly to default BootOrder."""

import argparse
import gzip
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import re
import shutil
import struct
import subprocess
import tarfile
import tempfile
import time
import uuid
import zlib

from landist_private_lan import newc

HERE = Path(__file__).resolve().parent
REPO = HERE.parents[1]
FIXED = Path('EFI/Microsoft/Boot')
ENTRY = '{ba79bc32-2519-4af8-b68a-a870917ad607}'
POOL_ID = 'a' * 32
INST_A = '1' * 32
INST_B = '2' * 32
EFI_GLOBAL = '8be4df61-93ca-11d2-aa0d-00e098032b8c'


def run_cmd(*args, cwd=None, timeout=30) -> bytes:
    proc = subprocess.run(args, cwd=cwd, capture_output=True, timeout=timeout)
    if proc.returncode:
        raise RuntimeError(f'{args}: {proc.returncode}: {proc.stdout!r} {proc.stderr!r}')
    return proc.stdout


def build_store(path: Path, label: str) -> None:
    editor = Path(os.environ['SystemRoot']) / 'System32/bcdedit.exe'
    run_cmd(editor, '/createstore', path)

    def edit(*args):
        return run_cmd(editor, '/store', path, *args)

    edit('/create', '{bootmgr}', '/d', 'Windows Boot Manager')
    edit('/create', ENTRY, '/d', f'QA-BCD-{label}', '/application', 'osloader')
    for object_id, settings in [
        (
            '{bootmgr}',
            {
                'device': 'boot',
                'displaybootmenu': 'yes',
                'timeout': '240',
                'displayorder': ENTRY,
                'default': ENTRY,
                'locale': 'en-US',
            },
        ),
        (
            ENTRY,
            {
                'device': 'boot',
                'osdevice': 'boot',
                'systemroot': r'\Windows',
                'path': r'\Windows\system32\winload.efi',
                'bootmenupolicy': 'legacy',
            },
        ),
    ]:
        for key, value in settings.items():
            edit('/set', object_id, key, value)
    listing = edit('/enum', 'all', '/v')
    if f'QA-BCD-{label}'.encode() not in listing or path.read_bytes()[:4] != b'regf':
        raise ValueError('offline BCD did not verify')


def copy_bootmgr_tree(target_dir: Path, windows: Path, efi_binary: Path) -> None:
    (target_dir / 'en-US').mkdir(parents=True, exist_ok=True)
    shutil.copy(windows / 'Boot/EFI/en-US/bootmgfw.efi.mui', target_dir / 'en-US')
    if not (target_dir / 'Resources').exists():
        shutil.copytree(windows / 'Boot/Resources', target_dir / 'Resources')
    (target_dir / 'Fonts').mkdir(exist_ok=True)
    for font in ('wgl4_boot.ttf', 'segoe_slboot.ttf', 'segoen_slboot.ttf', 'segmono_boot.ttf'):
        shutil.copy(windows / 'Boot/Fonts' / font, target_dir / 'Fonts')
    shutil.copy(efi_binary, target_dir / 'bootmgfw.efi')


def create_empty_gpt_disk(disk_path: Path, esp_bytes: int = 64 << 20) -> None:
    start = 2048
    end = start + esp_bytes // 512 - 1
    last = end + 2048
    entries = bytearray(128 * 128)
    struct.pack_into(
        '<16s16sQQQ72s',
        entries,
        0,
        uuid.UUID('c12a7328-f81f-11d2-ba4b-00a0c93ec93b').bytes_le,
        uuid.uuid4().bytes_le,
        start,
        end,
        0,
        'QA ESP'.encode('utf-16-le'),
    )
    disk_id = uuid.uuid4().bytes_le
    with disk_path.open('xb') as disk:
        disk.truncate((last + 1) * 512)
        disk.seek(446)
        disk.write(struct.pack('<B3sB3sII', 0, b'\0\x02\0', 0xEE, b'\xff' * 3, 1, last))
        disk.seek(510)
        disk.write(b'\x55\xaa')
        for current, other, array in ((1, last, 2), (last, 1, last - 32)):
            header = bytearray(
                struct.pack(
                    '<8s4I4Q16sQ3I',
                    b'EFI PART',
                    65536,
                    92,
                    0,
                    0,
                    current,
                    other,
                    34,
                    last - 33,
                    disk_id,
                    array,
                    128,
                    128,
                    zlib.crc32(entries),
                )
            )
            struct.pack_into('<I', header, 16, zlib.crc32(header))
            disk.seek(current * 512)
            disk.write(header)
            disk.seek(array * 512)
            disk.write(entries)


def populate_fat32_esp_via_linux(tools: Path, work: Path, esp_root: Path, disk_path: Path) -> None:
    desktop = REPO / '.tmp/linux-desktops/debian'
    kit = REPO / '.tmp/p4-standalone-qa-20261205'
    tar_path = work / 'esp.tar'
    with tarfile.open(tar_path, 'w') as tf:
        for item in sorted(esp_root.rglob('*')):
            rel = item.relative_to(esp_root).as_posix()
            tf.add(item, arcname=rel, recursive=False)

    extra = {}
    with tarfile.open(next(kit.glob('dosfstools-*.apk')), 'r:gz') as apk:
        extra['mkfs.fat'] = (0o100755, apk.extractfile('sbin/mkfs.fat').read())
    with tarfile.open(next(kit.glob('musl-1.*.apk')), 'r:gz') as apk:
        extra['usr/lib/ld-musl-x86_64.so.1'] = (0o100755, apk.extractfile('lib/ld-musl-x86_64.so.1').read())

    init_script = b'''#!/bin/sh
set -eu
export PATH=/usr/sbin:/usr/bin:/sbin:/bin
mkdir -p /dev /sys /proc /mnt
mount -t devtmpfs devtmpfs /dev
exec </dev/null >/dev/ttyS0 2>&1
trap 'echo QA_FAT_FAILED; busybox poweroff -f' EXIT
mount -t sysfs sysfs /sys
mount -t proc proc /proc
for module in virtio_pci virtio_blk fat vfat nls_cp437 nls_iso8859-1 nls_ascii; do modprobe "$module" || true; done
for attempt in $(busybox seq 1 30); do [ -b /dev/vda1 ] && [ -b /dev/vdb ] && break; sleep 1; done
/mkfs.fat -F 32 -n "QA ESP" /dev/vda1
mount -t vfat /dev/vda1 /mnt
busybox tar -xf /dev/vdb -C /mnt
sync
umount /mnt
sync
echo QA_FAT_OK
trap - EXIT
busybox poweroff -f
'''
    extra['fat-init'] = (0o100755, init_script)
    for name in tuple(extra):
        for parent in PurePosixPath(name).parents:
            if str(parent) != '.':
                extra.setdefault(str(parent), (0o40755, b''))

    initrd_path = work / 'fat-populate.initrd'
    with initrd_path.open('wb') as out, (desktop / 'initrd').open('rb') as orig:
        shutil.copyfileobj(orig, out)
        out.write(bytes(-out.tell() % 4))
        out.write(gzip.compress(newc((k, *extra[k]) for k in sorted(extra)), compresslevel=1))

    qemu = tools / 'qemu-2025/qemu-system-x86_64.exe'
    cmd = [
        qemu,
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
        desktop / 'kernel',
        '-initrd',
        initrd_path,
        '-append',
        'rdinit=/fat-init console=ttyS0 panic=1 quiet',
        '-drive',
        f'if=virtio,format=raw,file={disk_path}',
        '-drive',
        f'if=virtio,format=raw,readonly=on,file={tar_path}',
    ]
    res = subprocess.run(cmd, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, timeout=90, check=True)
    if b'QA_FAT_OK' not in res.stdout or b'QA_FAT_FAILED' in res.stdout:
        raise RuntimeError(f'FAT32 ESP populate failed: {res.stdout.decode(errors="replace")}')


def boot_ovmf(tools: Path, work: Path, output: Path, preparing: bool = False) -> None:
    qemu = tools / 'qemu-2025'
    args = [
        qemu / 'qemu-system-x86_64.exe',
        '-machine',
        'q35,accel=tcg',
        '-m',
        '512',
        '-drive',
        f'if=pflash,format=raw,readonly=on,file={tools / "OVMF_CODE_4M.fd"}',
        '-drive',
        'if=pflash,format=raw,file=vars.fd',
        '-drive',
        'if=ide,format=raw,file=disk.raw',
        '-nic',
        'none',
        '-display',
        'none',
        '-serial',
        'file:serial.log',
        '-qmp',
        'stdio',
        '-no-reboot',
    ]
    transcript = output / 'qmp.jsonl'
    with (
        (output / 'stderr.txt').open('wb') as err,
        transcript.open('wb') as log,
        subprocess.Popen(args, cwd=work, stdin=subprocess.PIPE, stdout=log, stderr=err) as proc,
    ):
        try:
            def send(name, **kwargs):
                proc.stdin.write(json.dumps({'execute': name, 'arguments': kwargs}).encode() + b'\n')
                proc.stdin.flush()

            send('qmp_capabilities')
            start = time.monotonic()
            if preparing:
                proc.wait(timeout=45)
                if proc.returncode:
                    raise RuntimeError('firmware setup failed')
                return
            for delay in (12, 25):
                time.sleep(max(0, start + delay - time.monotonic()))
                send('screendump', filename=str(output / f'frame-{delay}.png'), format='png')
            time.sleep(1)
            send('quit')
            proc.wait(timeout=10)
            reply = transcript.read_bytes()
            if proc.returncode or b'"error"' in reply or not (output / 'frame-25.png').is_file():
                raise RuntimeError(f'frame capture failed: {reply!r}')
        finally:
            if proc.poll() is None:
                proc.kill()
                proc.wait(timeout=5)
            if (work / 'serial.log').exists():
                shutil.copyfile(work / 'serial.log', output / 'serial.txt')


def emit_option(work: Path, inst_id: str, out_name: str) -> bytes:
    subprocess.run(
        ['go', 'test', './internal/factorynative', '-run', '^TestEmitDisposableInstanceOption$', '-count=1'],
        cwd=REPO / 'cloudos/core',
        check=True,
        timeout=60,
        env={
            **os.environ,
            'GOWORK': 'off',
            'CLOUDOS_TEST_INSTANCE_OPTION_DIR': str(work),
            'CLOUDOS_TEST_POOL_ID': POOL_ID,
            'CLOUDOS_TEST_INSTANCE_ID': inst_id,
            'CLOUDOS_TEST_OPTION_FILE': out_name,
        },
    )
    return (work / out_name).read_bytes()


def extract_orders(clean_log: str) -> list[bytes]:
    return [
        bytes.fromhex(value)
        for value in re.findall(
            r"EFIGlobalVariable:BootOrder' DataSize = 0x[0-9A-Fa-f]+\s+00000000: ([0-9A-Fa-f ]+)\*",
            clean_log,
        )
    ]


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--tools', type=Path, default=REPO / '.tmp/layerboot-tools')
    parser.add_argument(
        '--evidence',
        type=Path,
        default=REPO / '.tmp/multios-stage6-evidence/win-alternating',
    )
    args = parser.parse_args()
    tools = args.tools.resolve()
    evidence = args.evidence.resolve()
    if evidence.exists():
        shutil.rmtree(evidence)
    evidence.mkdir(parents=True)

    with tempfile.TemporaryDirectory(prefix='multios-win-alt-') as temporary:
        work = Path(temporary)
        root = work / 'esp'
        windows = Path(os.environ['SystemRoot'])
        efi = windows / 'Boot/EFI/bootmgfw.efi'

        target_a = Path('EFI/CloudOS/Instances') / POOL_ID / INST_A
        target_b = Path('EFI/CloudOS/Instances') / POOL_ID / INST_B

        copy_bootmgr_tree(root / FIXED, windows, efi)
        copy_bootmgr_tree(root / target_a, windows, efi)
        copy_bootmgr_tree(root / target_b, windows, efi)

        build_store(work / 'bcd-factory', 'FACTORY')
        build_store(work / 'bcd-wina', 'WINA')
        build_store(work / 'bcd-winb', 'WINB')
        shutil.copyfile(work / 'bcd-factory', root / FIXED / 'BCD')
        shutil.copyfile(work / 'bcd-wina', root / target_a / 'BCD')
        shutil.copyfile(work / 'bcd-winb', root / target_b / 'BCD')

        disk_path = work / 'disk.raw'
        create_empty_gpt_disk(disk_path)

        option_a = emit_option(work, INST_A, 'option-a.bin')
        option_b = emit_option(work, INST_B, 'option-b.bin')
        if option_a == option_b:
            raise RuntimeError('expected distinct short-path EFI load options for Win-A and Win-B')
        (evidence / 'option-a.bin').write_bytes(option_a)
        (evidence / 'option-b.bin').write_bytes(option_b)

        script = [
            '@echo -off',
            'fs0:',
            'if exist step2.txt then',
            '  echo QA-DEFAULT-RETURN-AFTER-B',
            '  dmpstore BootNext',
            '  dmpstore BootOrder',
            '  reset -s',
            'endif',
            'if exist step1.txt then',
            '  echo QA-DEFAULT-RETURN-AFTER-A',
            '  dmpstore BootNext',
            '  dmpstore BootOrder',
            '  echo STEP2 > step2.txt',
            f'  setvar BootNext -guid {EFI_GLOBAL} -nv -bs -rt =H027E',
            '  dmpstore BootNext',
            '  reset -s',
            'endif',
            'echo STEP1 > step1.txt',
            'dmpstore BootOrder',
            f'setvar Boot7E01 -guid {EFI_GLOBAL} -nv -bs -rt =H{option_a.hex()}',
            f'setvar Boot7E02 -guid {EFI_GLOBAL} -nv -bs -rt =H{option_b.hex()}',
            f'setvar BootNext -guid {EFI_GLOBAL} -nv -bs -rt =H017E',
            'dmpstore BootNext',
            'dmpstore BootOrder',
            'reset -s',
        ]
        (root / 'startup.nsh').write_bytes(('\r\n'.join(script) + '\r\n').encode())

        populate_fat32_esp_via_linux(tools, work, root, disk_path)

        shutil.copyfile(tools / 'OVMF_VARS_4M.fd', work / 'vars.fd')
        original_order = None
        phases = [
            ('01-setup-both-arm-a', True),
            ('02-boot-win-a', False),
            ('03-return-a-arm-b', True),
            ('04-boot-win-b', False),
            ('05-return-b', True),
        ]
        summary = {'poolId': POOL_ID, 'winA': INST_A, 'winB': INST_B, 'phases': {}}

        for phase, preparing in phases:
            out = evidence / phase
            out.mkdir()
            boot_ovmf(tools, work, out, preparing=preparing)
            raw_serial = (out / 'serial.txt').read_text(errors='replace')
            log = re.sub(r'\x1b\[[0-9;=]*[A-Za-z]', '', raw_serial)
            orders = extract_orders(log)

            if phase == '01-setup-both-arm-a':
                if not re.search(r"BootNext' DataSize = 0x02\s+00000000:\s+01 7E", log):
                    raise RuntimeError('BootNext=7E01 setup failed')
                if len(orders) != 2 or not orders[0] or orders[0] != orders[1]:
                    raise RuntimeError('BootOrder mutated during registration')
                unpacked = [x[0] for x in struct.iter_unpack('<H', orders[0])]
                if 0x7E01 in unpacked or 0x7E02 in unpacked:
                    raise RuntimeError('unlisted instance options leaked into BootOrder')
                original_order = orders[0]
                summary['initialBootOrderHex'] = original_order.hex()

            elif phase == '02-boot-win-a':
                if 'BdsDxe: starting Boot7E01' not in log or 'BdsDxe: starting Boot7E02' in log:
                    raise RuntimeError('firmware did not exclusively dispatch Boot7E01 for Win-A')
                frame_a = out / 'frame-25.png'
                shutil.copyfile(frame_a, evidence / 'win-a-frame-25.png')
                summary['winAFrameSha256'] = hashlib.sha256(frame_a.read_bytes()).hexdigest()

            elif phase == '03-return-a-arm-b':
                if 'QA-DEFAULT-RETURN-AFTER-A' not in log or 'BdsDxe: starting Boot7E01' in log:
                    raise RuntimeError('did not return to default entry after Win-A')
                if not re.search(r'dmpstore: No matching variables found\.[^\n]*Name BootNext\b', log):
                    raise RuntimeError('BootNext was not consumed during Win-A boot')
                if not re.search(r"BootNext' DataSize = 0x02\s+00000000:\s+02 7E", log):
                    raise RuntimeError('BootNext=7E02 arming failed')
                if orders != [original_order]:
                    raise RuntimeError('BootOrder drifted after Win-A return')

            elif phase == '04-boot-win-b':
                if 'BdsDxe: starting Boot7E02' not in log or 'BdsDxe: starting Boot7E01' in log:
                    raise RuntimeError('firmware did not exclusively dispatch Boot7E02 for Win-B')
                frame_b = out / 'frame-25.png'
                shutil.copyfile(frame_b, evidence / 'win-b-frame-25.png')
                summary['winBFrameSha256'] = hashlib.sha256(frame_b.read_bytes()).hexdigest()

            elif phase == '05-return-b':
                if 'QA-DEFAULT-RETURN-AFTER-B' not in log or 'BdsDxe: starting Boot7E02' in log:
                    raise RuntimeError('did not return to default entry after Win-B')
                if not re.search(r'dmpstore: No matching variables found\.[^\n]*Name BootNext\b', log):
                    raise RuntimeError('BootNext was not consumed during Win-B boot')
                if "EFIGlobalVariable:BootNext' DataSize" in log or orders != [original_order]:
                    raise RuntimeError('BootOrder changed or BootNext remained after Win-B return')

            summary['phases'][phase] = 'PASS'

        if summary['winAFrameSha256'] == summary['winBFrameSha256']:
            raise RuntimeError('expected distinct rendered BCD screens for Win-A and Win-B')

        (evidence / 'verified.json').write_text(json.dumps(summary, indent=2) + '\n', encoding='utf-8')
        print('PASS:', json.dumps(summary))


if __name__ == '__main__':
    main()
