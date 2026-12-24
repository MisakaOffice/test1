"""From repo root: python -B cloudos/tests/instance_boot_linux_qa.py

Direct-kernel Linux QA, no host drive, networking or firmware store attached.
The optional Go overlay adds a private test, never replaces production code.
Each invocation compiles current sources and retains its own serial log in TEMP.
"""

import argparse
import gzip
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import re
import subprocess
import tarfile
import tempfile

from landist_private_lan import newc


REPO = Path(__file__).resolve().parents[2]
CORE = REPO / 'cloudos/core'
TEMP = Path(tempfile.gettempdir())
PATTERNS = {
    'factorynative': '^Test(Instance|OperatorSuppliedMicrosoftEFI|SealStoreDoesNotTrustLinksOrLooseModes)',
    'fastboot-restore': '^TestFastbootTenOfflineRestoreCycles$',
    'fastboot-check': '^Test(ReadyBoot|FastbootCheck|WindowsForeignParentDoesNotConsumeReturn|WindowsSlotAndCrossInstanceReturn)',
    'fastboot': '^Test(CheckSpace|Ledger|Probe)',
    'systemcatalog': '^Test(VerifiedBootCancelled|WithBoot|BootDeployment|SeparatePoolRecoveryRequiresExclusiveLock)',
}
def only(paths):
    paths = list(paths)
    if len(paths) != 1:
        raise ValueError(f'expected one matching fixture, found {paths}')
    return paths[0]


def fat_setup(files, ram):
    kit = REPO / '.tmp/p4-standalone-qa-20261205'
    for package, name, dest in [('dosfstools', 'sbin/mkfs.fat', 'sbin/mkfs.fat'),
                                ('libeconf', 'usr/lib/libeconf.so.0', 'usr/lib/libeconf.so.0'),
                                ('blkid', 'sbin/blkid', 'usr/sbin/blkid')]:
        with tarfile.open(only(kit.glob(f'{package}-*.apk')), 'r:gz') as archive:
            files[dest] = (0o100755, archive.extractfile(name).read())
    for src, dest in [('lib/ld-musl-x86_64.so.1', 'lib/ld-musl-x86_64.so.1'),
                      ('usr/lib/libblkid.so.1.1.0', 'usr/lib/libblkid.so.1')]:
        files[dest] = (0o100755, (ram / src).read_bytes())
    modules = ['loop', 'fat', 'vfat', 'nls_cp437', 'nls_iso8859-1', 'nls_utf8']
    for module in modules:
        files[f'mods/{module}.ko'] = (0o100644, only((ram / 'lib/modules').rglob(f'{module}.ko')).read_bytes())
    return f'''for mod in {' '.join(modules)}; do bb insmod /mods/$mod.ko; done
bb touch /tmp/esp.raw
bb truncate -s 64M /tmp/esp.raw
bb losetup /dev/loop0 /tmp/esp.raw
/sbin/mkfs.fat -F 32 /dev/loop0
/usr/sbin/blkid -p -o export /dev/loop0
bb mkdir /esp
bb mount -t vfat /dev/loop0 /esp
bb mkdir -p /esp/EFI/Microsoft/Boot /esp/EFI/CloudOS
bb cp /manager.efi /esp/EFI/Microsoft/Boot/bootmgfw.efi
bb cp /cold.bcd /esp/EFI/Microsoft/Boot/BCD
bb umount /esp
export INSTANCE_BOOT_QA_FAT=guest-ram-loop
'''


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--package', choices=PATTERNS, action='append')
    parser.add_argument('--fixture', type=Path, help='fixture directory containing ram and vmlinuz-virt')
    parser.add_argument('--cold-bcd', type=Path)
    parser.add_argument('--resume-bcd', type=Path)
    parser.add_argument('--efi', type=Path, default=Path(os.environ['SystemRoot']) / 'Boot/EFI/bootmgfw.efi')
    parser.add_argument('--no-fat', action='store_true', help='omit the extra loop-backed ESP test')
    args = parser.parse_args()
    packages = args.package or ['factorynative', 'systemcatalog']
    work = Path(tempfile.mkdtemp(prefix='instance-boot-linux-qa-'))
    print(f'Evidence: {work}', flush=True)
    fixture = args.fixture or only(TEMP.glob('cloudos-userdisk-fixture-*'))
    ram = fixture / 'ram'
    files = {'bin/busybox': (0o100755, (ram / 'bin/busybox.static').read_bytes())}
    init = '''#!/bin/busybox sh
set -eu
bb() { /bin/busybox "$@"; }
trap 'echo QA_EXIT=$?; bb poweroff -f' EXIT
bb mkdir -p /dev /proc /sys /tmp /run
bb mount -t devtmpfs devtmpfs /dev
bb mount -t proc proc /proc
bb mount -t sysfs sysfs /sys
bb mount -t tmpfs tmpfs /tmp
bb uname -a
'''
    env = dict(os.environ, GOWORK='off', GOOS='linux', GOARCH='amd64', CGO_ENABLED='0', GOPROXY='off', GOTOOLCHAIN='local',
               GOCACHE=str(TEMP / 'instance-boot-linux-qa-work/cache'), GOTMPDIR=str(work), GOTELEMETRY='off')
    if 'factorynative' in packages:
        cold = args.cold_bcd or only(TEMP.glob('cloudos-bcd-enum-*/bcd'))
        resume = args.resume_bcd or only(Path('C:/CloudOS-Landist-QA').glob('fresh-p3-e-*/final-tools/BCD'))
        for name, source, variable in [('cold.bcd', cold, 'FACTORY_TEST_INSTANCE_BCD'),
                                       ('manager.efi', args.efi, 'FACTORY_TEST_EFI'),
                                       ('resume.bcd', resume, 'FACTORY_TEST_INSTANCE_RESUME_BCD')]:
            data = source.read_bytes()
            print(name, hashlib.sha256(data).hexdigest(), flush=True)
            files[name] = (0o100400, data)
            init += f'export {variable}=/{name}\n'
        if not args.no_fat:
            init += fat_setup(files, ram)
    for package in packages:
        cmd = ['go', 'test', '-mod=readonly', '-vet=off', '-c', '-o', str(work / package)]
        if package == 'factorynative' and not args.no_fat:
            name = 'instance_boot_private_qa_linux_test.go'
            virtual = CORE / 'internal/factorynative' / name
            if virtual.exists():
                raise ValueError(f'refusing to replace {virtual}')
            source = Path(__file__).with_name('testdata') / 'instance_boot_fat_linux_test.go'
            overlay = work / 'overlay.json'
            overlay.write_text(json.dumps({'Replace': {str(virtual): str(source)}}), encoding='utf-8')
            cmd += ['-overlay', str(overlay)]
        source_package = 'factorynative' if package in ('fastboot-check', 'fastboot-restore') else package
        subprocess.run(cmd + [f'./internal/{source_package}'], cwd=CORE, env=env, timeout=60, check=True)
        files[package] = (0o100755, (work / package).read_bytes())
        init += f'/{package} -test.v -test.count=1 -test.timeout=40s -test.run "{PATTERNS[package]}"\n'
    if 'factorynative' in packages and not args.no_fat:
        init += '''bb mount -t vfat -o ro /dev/loop0 /esp
bb cmp /cold.bcd /esp/EFI/Microsoft/Boot/BCD
bb cmp /manager.efi /esp/EFI/Microsoft/Boot/bootmgfw.efi
bb umount /esp
bb losetup -d /dev/loop0
'''
    files['init'] = (0o100755, init.encode())
    for name in tuple(files):
        for parent in PurePosixPath(name).parents:
            if str(parent) != '.':
                files.setdefault(str(parent), (0o40755, b''))
    initrd = work / 'initramfs.gz'
    initrd.write_bytes(gzip.compress(newc((name, *files[name]) for name in sorted(files)), compresslevel=1))
    qemu = REPO / '.tmp/layerboot-tools/qemu-2025'
    cpu = ['-cpu', 'max'] if any(package.startswith('fastboot') for package in packages) else []
    cmd = [qemu / 'qemu-system-x86_64.exe', '-L', qemu / 'share', '-machine', 'q35,accel=tcg', *cpu,
           '-m', '768', '-smp', '2', '-nodefaults', '-no-user-config', '-display', 'none', '-nic', 'none',
           '-monitor', 'none', '-serial', 'stdio', '-no-reboot', '-kernel', fixture / 'vmlinuz-virt',
           '-initrd', initrd, '-append', 'console=ttyS0 quiet panic=-1']
    log = work / 'serial.log'
    with log.open('xb') as output:
        subprocess.run(cmd, cwd=work, stdin=subprocess.DEVNULL, stdout=output, stderr=subprocess.STDOUT,
                       timeout=60, check=True, creationflags=subprocess.CREATE_NO_WINDOW)
    text = log.read_text(encoding='utf-8', errors='replace')
    print(text.encode('ascii', 'backslashreplace').decode())
    if (not re.search(r'^QA_EXIT=0$', text, re.M) or len(re.findall(r'^PASS$', text, re.M)) != len(packages)
            or re.search(r'--- SKIP:|no tests to run', text)
            or ('factorynative' in packages and not args.no_fat and '--- PASS: TestInstanceQAFAT32Deployment ' not in text)):
        raise SystemExit(f'incomplete or failed guest tests: {log}')


if __name__ == '__main__':
    main()
