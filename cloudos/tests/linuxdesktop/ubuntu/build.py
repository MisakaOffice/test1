"""Build on a private Windows volume using QEMU, Git GnuPG and curl."""

import argparse
import hashlib
import io
import json
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile


HERE = Path(__file__).resolve().parent
BASE = 'https://cloud-images.ubuntu.com/minimal/releases/noble/release-20261203'
IMAGE = 'ubuntu-24.04-minimal-cloudimg-amd64.img'
BOOT = 'ubuntu-24.04-minimal-cloudimg-amd64-vmlinuz-generic'
SIGNER = 'D2EB44626FDDC30B513D5BB71A5D6C4C7DB87C81'
CMDLINE = 'root=/dev/vda rootfstype=ext4 rw console=tty0 console=ttyS0,115200 cloudos.instance=b3e7d27800c94ab895d68f36cd11f271 cloudos.mode=persist desktop_proof=1 systemd.mask=serial-getty@ttyS0.service'


def digest(path):
    with path.open('rb') as stream:
        return hashlib.file_digest(stream, 'sha256').hexdigest()


def verify(work, gpg):
    for name, url in [(IMAGE, f'{BASE}/{IMAGE}'), ('SHA256SUMS', f'{BASE}/SHA256SUMS'),
                      ('SHA256SUMS.gpg', f'{BASE}/SHA256SUMS.gpg'),
                      *[(f'unpacked-{name}', f'{BASE}/unpacked/{name}') for name in [BOOT, 'SHA256SUMS', 'SHA256SUMS.gpg']],
                      ('cloud.asc', f'https://keyserver.ubuntu.com/pks/lookup?op=get&search=0x{SIGNER}')]:
        if not (work / name).exists():
            subprocess.run(['curl.exe', '-fLSs', '--retry', '3', '--max-time', '900', '-o', name, url], cwd=work, check=True)
    (work / 'gpg').mkdir(exist_ok=True)
    cmd = [gpg, '--homedir', './gpg', '--batch']
    subprocess.run(cmd + ['--import', 'cloud.asc'], cwd=work, check=True)
    for prefix, name in [('', IMAGE), ('unpacked-', BOOT)]:
        sums = prefix + 'SHA256SUMS'
        signature = subprocess.check_output(cmd + ['--status-fd', '1', '--verify', sums + '.gpg', sums], cwd=work)
        if f'[GNUPG:] VALIDSIG {SIGNER} '.encode() not in signature:
            raise ValueError('unexpected image signer')
        (work / (prefix + 'signature.txt')).write_bytes(signature)
        if f'{digest(work / (prefix + name))} *{name}' not in (work / sums).read_text().splitlines():
            raise ValueError('cloud image checksum mismatch')


def seed(work, filename, names):
    with tarfile.open(work / filename, 'x') as archive:
        for name in names:
            data = (HERE / name).read_bytes().replace(b'\r\n', b'\n')
            entry = tarfile.TarInfo(name)
            entry.size = len(data)
            archive.addfile(entry, io.BytesIO(data))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--qemu', required=True, type=Path)
    parser.add_argument('--output', required=True, type=Path)
    parser.add_argument('--work', type=Path, help='private build directory; may contain checksum-verified downloads')
    parser.add_argument('--gpg', default='C:/Program Files/Git/usr/bin/gpg.exe')
    parser.add_argument('--finish', action='store_true', help='resume after BUILD_COMPLETE in the private build log')
    args = parser.parse_args()
    dest = args.output.resolve()
    if dest.exists():
        raise FileExistsError(dest)
    dest.parent.mkdir(parents=True, exist_ok=True)
    work = args.work.resolve() if args.work else Path(tempfile.mkdtemp(prefix='ubuntu-build-', dir=dest.parent))
    if shutil.disk_usage(work).free < 16 * 2**30:
        raise OSError('need 16 GiB available on build volume')
    print('Private build directory:', work, flush=True)
    verify(work, args.gpg)
    qemu = args.qemu.resolve()
    base = [qemu / 'qemu-system-x86_64.exe', '-L', qemu / 'share', '-machine', 'q35,accel=tcg', '-cpu', 'max',
            '-smp', '3', '-m', '3072', '-vga', 'std', '-display', 'none', '-monitor', 'none', '-no-reboot', '-no-user-config']
    stage = work / 'result'
    if not args.finish:
        build_root(work, qemu, base, stage)
    finish(work, qemu, base, stage, dest)


def build_root(work, qemu, base, stage):
    stage.mkdir()
    seed(work, 'seed.tar', ['build-guest.sh', 'probe.sh'])
    subprocess.run([qemu / 'qemu-img.exe', 'create', '-f', 'qcow2', '-F', 'qcow2', '-b', IMAGE, 'builder.qcow2', '9G'], cwd=work, check=True)
    drives = ['-drive', 'file=builder.qcow2,if=virtio,format=qcow2']
    for name, size in [('result/root.ext4', 4096), ('kernel.buf', 128), ('initrd.buf', 256)]:
        with (work / name).open('xb') as stream:
            subprocess.run(['fsutil.exe', 'sparse', 'setflag', str(work / name)], check=True)
            stream.truncate(size * 2**20)
        drives += ['-drive', f'file={name},if=virtio,format=raw']
    bootstrap = 'mkdir -p /opt/desktop-build; cd /opt/desktop-build; tar xf /dev/vde && exec /bin/bash build-guest.sh'
    subprocess.run(base + drives + ['-drive', 'file=seed.tar,format=raw,if=virtio,readonly=on', '-kernel', 'unpacked-' + BOOT,
        '-append', f'root=/dev/vda1 rw console=ttyS0,115200 net.ifnames=0 init=/bin/bash -- -c "{bootstrap}"',
        '-nic', 'user,model=virtio-net-pci', '-serial', 'file:build-serial.log'], cwd=work, check=True, timeout=3600)


def export(work, stage, text, name):
    count, sha = re.findall(rf'^EXPORT {name} (\d+) ([a-f0-9]{{64}})$', text, re.M)[-1]
    with (work / f'{name}.buf').open('rb') as source:
        (stage / name).write_bytes(source.read(int(count)))
    if digest(stage / name) != sha:
        raise ValueError(f'{name} export mismatch')


def finish(work, qemu, base, stage, dest):
    buildlog = work / 'build-serial.log'
    text = buildlog.read_bytes().replace(b'\r', b'').decode(errors='replace')
    if not re.search(r'^BUILD_COMPLETE$', text, re.M):
        raise RuntimeError(f'guest build did not complete: {buildlog}')
    export(work, stage, text, 'kernel')
    seedname = 'initrd-tools-seed.tar'
    seed(work, seedname, ['prepare-initrd.sh', 'initrd-hook.sh', 'initrd-proof.sh'])
    bootstrap = 'mkdir -p /opt/desktop-initrd; cd /opt/desktop-initrd; tar xf /dev/vdc && exec /bin/bash prepare-initrd.sh'
    subprocess.run(base + ['-kernel', 'result/kernel', '-append', f'root=/dev/vda rw console=ttyS0 init=/bin/bash -- -c "{bootstrap}"',
        '-serial', 'file:initrd-prepare.log', '-nic', 'none', '-drive', 'file=result/root.ext4,if=virtio,format=raw',
        '-drive', 'file=initrd.buf,if=virtio,format=raw', '-drive', f'file={seedname},if=virtio,format=raw,readonly=on'],
        cwd=work, check=True, timeout=600)
    text = (work / 'initrd-prepare.log').read_bytes().replace(b'\r', b'').decode(errors='replace')
    if not re.search('^INITRD_PREPARED$', text, re.M):
        raise RuntimeError('initramfs preparation failed')
    export(work, stage, text, 'initrd')
    disk = ['-drive', 'file=root.ext4,format=raw,if=virtio,snapshot=on', '-nic', 'none']
    subprocess.run(base + ['-kernel', 'kernel', '-initrd', 'initrd', '-append', 'console=ttyS0 root=/dev/vda desktop_initrd_proof=1',
        '-serial', 'file:initrd-tools.log'] + disk, cwd=stage, check=True, timeout=160)
    proof = (stage / 'initrd-tools.log').read_bytes().replace(b'\r', b'')
    if b'\nINITRD_TOOLS_OK\n' not in proof or b'Power down' not in proof:
        raise ValueError('initrd runtime check failed')
    subprocess.run([sys.executable, '-B', HERE / 'check-root.py', '--qemu', qemu, '--source', stage, '--output', dest], check=True)
    for name in ['SHA256SUMS', 'SHA256SUMS.gpg', 'signature.txt', 'unpacked-SHA256SUMS',
                 'unpacked-SHA256SUMS.gpg', 'unpacked-signature.txt', 'build-serial.log']:
        shutil.copyfile(work / name, dest / name)
    (dest / 'manifest.json').write_text(json.dumps({'source': f'{BASE}/{IMAGE}', 'signer': SIGNER, 'cmdline': CMDLINE,
        'sha256': {name: digest(dest / name) for name in ['root.ext4', 'kernel', 'initrd', 'serial.log', 'initrd-tools.log']}}, indent=2))
    print('Verified desktop:', dest)


if __name__ == '__main__':
    main()
