"""Cold-boot a disposable QEMU FAT disk; inspect the saved guest frames for the BCD label."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import struct
import subprocess
import tempfile
import time
import uuid
import zlib

from pyfatfs.PyFat import PyFat
from pyfatfs.PyFatFS import PyFatFS


HERE = Path(__file__).resolve().parent
INSTANCE = Path('EFI/CloudOS/Instances/QA01')
FIXED = Path('EFI/Microsoft/Boot')
SECOND = INSTANCE.with_name('QA02')
ENTRY = '{ba79bc32-2519-4af8-b68a-a870917ad607}'
CASES = {'both-ab': ('ALPHA', 'BRAVO'), 'both-ba': ('BRAVO', 'ALPHA'),
         'instance-only': ('ALPHA', None), 'fixed-only': (None, 'BRAVO'), 'neither': (None, None)}


def run(*args, cwd=None, timeout=25):
    proc = subprocess.run(args, cwd=cwd, capture_output=True, timeout=timeout)
    if proc.returncode:
        raise RuntimeError(f'{args}: {proc.returncode}: {proc.stdout!r} {proc.stderr!r}')
    return proc.stdout


def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def build_store(path, label):
    editor = Path(os.environ['SystemRoot']) / 'System32/bcdedit.exe'
    run(editor, '/createstore', path)

    def edit(*args):
        return run(editor, '/store', path, *args)

    edit('/create', '{bootmgr}', '/d', 'Windows Boot Manager')
    edit('/create', ENTRY, '/d', f'QA-BCD-{label}', '/application', 'osloader')
    for object_id, settings in [('{bootmgr}', {'device': 'boot', 'displaybootmenu': 'yes', 'timeout': '240',
                                               'displayorder': ENTRY, 'default': ENTRY, 'locale': 'en-US'}),
                                (ENTRY, {'device': 'boot', 'osdevice': 'boot', 'systemroot': r'\Windows',
                                         'path': r'\Windows\system32\winload.efi', 'bootmenupolicy': 'legacy'})]:
        for key, value in settings.items():
            edit('/set', object_id, key, value)
    listing = edit('/enum', 'all', '/v')
    if f'QA-BCD-{label}'.encode() not in listing or path.read_bytes()[:4] != b'regf':
        raise ValueError('offline BCD did not verify')
    return listing


def assets(root, windows, efi):
    for directory in (root / INSTANCE, root / FIXED):
        (directory / 'en-US').mkdir(parents=True)
        shutil.copy(windows / 'Boot/EFI/en-US/bootmgfw.efi.mui', directory / 'en-US')
        shutil.copytree(windows / 'Boot/Resources', directory / 'Resources')
        (directory / 'Fonts').mkdir()
        for font in ('wgl4_boot.ttf', 'segoe_slboot.ttf', 'segoen_slboot.ttf', 'segmono_boot.ttf'):
            shutil.copy(windows / 'Boot/Fonts' / font, directory / 'Fonts')
    shutil.copy(efi, root / INSTANCE / 'bootmgfw.efi')
    script = ['@echo -off', 'fs0:', 'ls']
    for part in INSTANCE.parts:
        script.extend([f'cd {part}', 'ls'])
    script.extend(['echo QA-LAUNCH-INSTANCE', 'bootmgfw.efi', 'echo QA-RETURNED'])
    (root / 'startup.nsh').write_bytes(('\r\n'.join(script) + '\r\n').encode())


def make_disk(work, esp_id=None):
    volume = work / 'fat.raw'
    size = 64 << 20
    with volume.open('xb') as stream:
        stream.truncate(size)
    fat = PyFat()
    fat.mkfs(str(volume), PyFat.FAT_TYPE_FAT32, size=size, label='QA ESP')
    fat.close()
    root = work / 'esp'
    with PyFatFS(str(volume)) as esp:
        for path in sorted(root.rglob('*')):
            name = path.relative_to(root).as_posix()
            if path.is_dir():
                esp.makedir(name)
            else:
                esp.writebytes(name, path.read_bytes())
    with PyFatFS(str(volume), read_only=True) as esp:
        for path in root.rglob('*'):
            if path.is_file() and esp.readbytes(path.relative_to(root).as_posix()) != path.read_bytes():
                raise ValueError(f'FAT readback failed: {path}')
    start = 2048
    end = start + size // 512 - 1
    last = end + 2048
    entries = bytearray(128 * 128)
    struct.pack_into('<16s16sQQQ72s', entries, 0, uuid.UUID('c12a7328-f81f-11d2-ba4b-00a0c93ec93b').bytes_le,
                     (esp_id or uuid.uuid4()).bytes_le, start, end, 0, 'QA ESP'.encode('utf-16-le'))
    disk_id = uuid.uuid4().bytes_le
    with (work / 'disk.raw').open('xb') as disk:
        disk.truncate((last + 1) * 512)
        disk.seek(446)
        disk.write(struct.pack('<B3sB3sII', 0, b'\0\x02\0', 0xee, b'\xff'*3, 1, last))
        disk.seek(510)
        disk.write(b'\x55\xaa')
        for current, other, array in ((1, last, 2), (last, 1, last - 32)):
            header = bytearray(struct.pack('<8s4I4Q16sQ3I', b'EFI PART', 65536, 92, 0, 0, current, other,
                                           34, last - 33, disk_id, array, 128, 128, zlib.crc32(entries)))
            struct.pack_into('<I', header, 16, zlib.crc32(header))
            disk.seek(current * 512)
            disk.write(header)
            disk.seek(array * 512)
            disk.write(entries)
        disk.seek(start * 512)
        with volume.open('rb') as source:
            shutil.copyfileobj(source, disk)


def boot(tools, work, output, preparing=False):
    qemu = tools / 'qemu-2025'
    args = [qemu / 'qemu-system-x86_64.exe', '-machine', 'q35,accel=tcg', '-m', '512',
            '-drive', f'if=pflash,format=raw,readonly=on,file={tools / "OVMF_CODE_4M.fd"}',
            '-drive', 'if=pflash,format=raw,file=vars.fd', '-drive', 'if=ide,format=raw,file=disk.raw',
            '-nic', 'none', '-display', 'none', '-serial', 'file:serial.log', '-qmp', 'stdio', '-no-reboot']
    transcript = output / 'qmp.jsonl'
    with (output / 'stderr.txt').open('wb') as err, transcript.open('wb') as log, subprocess.Popen(
            args, cwd=work, stdin=subprocess.PIPE, stdout=log, stderr=err) as proc:
        try:
            def send(name, **kwargs):
                proc.stdin.write(json.dumps({'execute': name, 'arguments': kwargs}).encode() + b'\n')
                proc.stdin.flush()

            send('qmp_capabilities')
            start = time.monotonic()
            if preparing:
                proc.wait(timeout=40)
                if proc.returncode:
                    raise RuntimeError('firmware setup failed')
                return
            for delay in (12, 25):
                time.sleep(max(0, start + delay - time.monotonic()))
                send('screendump', filename=str(output / f'frame-{delay}.png'), format='png')
            time.sleep(1)
            send('quit')
            proc.wait(timeout=8)
            reply = transcript.read_bytes()
            if proc.returncode or b'"error"' in reply or not (output / 'frame-25.png').is_file():
                raise RuntimeError(f'frame capture failed: {reply!r}')
        finally:
            if proc.poll() is None:
                proc.kill()
                proc.wait(timeout=5)
            shutil.copyfile(work / 'serial.log', output / 'serial.txt')


def bootnext(tools, work, output, target):
    other = SECOND if target == INSTANCE else INSTANCE
    setup = output / 'setup'
    setup.mkdir()
    commands = ['@echo -off', 'fs0:']
    for location in (target, other):
        commands.append(f'bcfg boot add 0 fs0:\\{location}\\bootmgfw.efi {location.name}')
    commands.extend(['bcfg boot dump -v', 'setvar BootNext -guid 8be4df61-93ca-11d2-aa0d-00e098032b8c -nv -bs -rt =H0300',
                     'dmpstore BootNext', 'reset -s'])
    script = ('\r\n'.join(commands) + '\r\n').encode()
    (work / 'esp/startup.nsh').write_bytes(script)
    (setup / 'startup.nsh').write_bytes(script)
    make_disk(work)
    boot(tools, work, setup, preparing=True)
    listing = re.sub(r'\x1b\[[0-9;=]*[A-Za-z]', '', (setup / 'serial.txt').read_text(errors='replace'))
    required = [r'Option: 00\. Variable: Boot0004\s+Desc\s*-\s*' + other.name,
                r'Option: 01\. Variable: Boot0003\s+Desc\s*-\s*' + target.name,
                r"EFIGlobalVariable:BootNext' DataSize = 0x02\s+00000000:\s+03 00"]
    if not all(re.search(pattern, listing) for pattern in required):
        raise ValueError(f'expected nondefault BootNext=Boot0003 ({target.name}); inspect {setup}')
    boot(tools, work, output)
    log = (output / 'serial.txt').read_text(errors='replace')
    if not re.search(r'BdsDxe: starting Boot0003 "' + target.name + '"', log):
        raise ValueError('no independent firmware dispatch evidence')


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--tools', type=Path, default=HERE.parents[1] / '.tmp/layerboot-tools')
    parser.add_argument('--case', choices=[*CASES, 'bootnext-qa01', 'bootnext-qa02'], action='append')
    opts = parser.parse_args()
    tools = opts.tools.resolve()
    windows = Path(os.environ['SystemRoot'])
    efi = windows / 'Boot/EFI/bootmgfw.efi'
    signature = run('pwsh.exe', '-NoProfile', '-NonInteractive', '-Command',
                    "$f=Get-Item \"$env:SystemRoot/Boot/EFI/bootmgfw.efi\"; $s=Get-AuthenticodeSignature $f.FullName; "
                    "if ($s.Status -ne 'Valid' -or $s.SignerCertificate.Subject -notmatch 'O=Microsoft Corporation,') {exit 1}; "
                    "$f.VersionInfo.FileVersion; $s.SignerCertificate.Subject")
    binary = efi.read_bytes()
    offset = struct.unpack_from('<I', binary, 60)[0]
    if binary[offset:offset + 6] != b'PE\0\0\x64\x86' or struct.unpack_from('<H', binary, offset + 92)[0] != 10:
        raise ValueError('not an AMD64 EFI application')
    output = Path(tempfile.mkdtemp(prefix='bcd-lookup-evidence-'))
    print(output, flush=True)
    metadata = {'efi': str(efi), 'signature': signature.decode().splitlines(), 'sha256': digest(efi),
                'firmware': {name: digest(tools / name) for name in ('OVMF_CODE_4M.fd', 'OVMF_VARS_4M.fd')},
                'qemu': run(tools / 'qemu-2025/qemu-system-x86_64.exe', '--version').decode().splitlines()[0]}
    (output / 'inputs.json').write_text(json.dumps(metadata, indent=2))
    with tempfile.TemporaryDirectory(prefix='bcd-lookup-disk-') as tmp:
        scratch = Path(tmp)
        for label in ('ALPHA', 'BRAVO'):
            listing = build_store(scratch / label, label)
            (output / f'{label}-bcd.txt').write_bytes(listing)
        for case in opts.case or [*CASES, 'bootnext-qa01', 'bootnext-qa02']:
            evidence = output / case
            evidence.mkdir()
            print(case, flush=True)
            with tempfile.TemporaryDirectory(dir=scratch) as machine:
                work = Path(machine)
                root = work / 'esp'
                assets(root, windows, efi)
                firmware_case = case.startswith('bootnext-')
                if firmware_case:
                    shutil.copytree(root / INSTANCE, root / SECOND)
                    placements = [(INSTANCE, 'ALPHA'), (SECOND, 'BRAVO'), (FIXED, None)]
                else:
                    placements = zip((INSTANCE, FIXED), CASES[case])
                stores = {}
                for location, label in placements:
                    if label:
                        shutil.copyfile(scratch / label, root / location / 'BCD')
                    stores[str(location)] = {'label': label, 'sha256': digest(root / location / 'BCD') if label else None}
                (evidence / 'stores.json').write_text(json.dumps(stores, indent=2))
                shutil.copy(tools / 'OVMF_VARS_4M.fd', work / 'vars.fd')
                if firmware_case:
                    bootnext(tools, work, evidence, INSTANCE if case.endswith('01') else SECOND)
                else:
                    make_disk(work)
                    boot(tools, work, evidence)
    print('Frames captured; inspect the visible entry labels, not just the menu title.')


if __name__ == '__main__':
    main()
