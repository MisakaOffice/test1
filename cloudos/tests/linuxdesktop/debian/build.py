"""Create and cold-boot an offline Debian/Openbox raw filesystem, never a host disk."""

import argparse
import gzip
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess


HERE = Path(__file__).resolve().parent
ISO = 'debian-live-13.8.0-amd64-lxde.iso'
BASE = 'https://cdimage.debian.org/debian-cd/13.8.0-live/amd64/iso-hybrid'
KEY = 'DF9B9C49EAA9298432589D76DA87E80D6294BE9B'
RELEASE = '6.12.117+deb13-amd64'
MODULES = 'virtio_pci virtio_blk ext4 ahci sd_mod loop overlay squashfs'.split()
ARGS = 'root={device} rootfstype=ext4 rw rootwait console=tty0 console=ttyS0,115200n8 cloudos.instance={instance} cloudos.mode={mode} cloudos.desktop-proof=1'


def digest(path, algorithm='sha256'):
    with path.open('rb') as stream:
        return hashlib.file_digest(stream, algorithm).hexdigest()


def payload():
    entries = [('cloudos-build', (HERE / 'early.sh').read_bytes(), 0o100755), ('payload', b'', 0o40755)]
    entries.extend((f'payload/{name}', (HERE / name).read_bytes(), 0o100755) for name in ['install.sh', 'probe.sh'])
    return archive(entries)


def archive(entries):
    result = bytearray()
    for index, (name, content, mode) in enumerate(entries + [('TRAILER!!!', b'', 0)]):
        content = content.replace(b'\r\n', b'\n')
        filename = name.encode() + b'\0'
        fields = (index + 1, mode, 0, 0, 1, 0, len(content), 0, 0, 0, 0, len(filename), 0)
        result += b'070701' + ''.join(f'{field:08x}' for field in fields).encode() + filename
        result += bytes(-len(result) % 4) + content
        result += bytes(-len(result) % 4)
    return result


def desktop_initrd(work, dest, sevenzip):
    subprocess.run([sevenzip, 'x', '-y', 'iso/live/filesystem.squashfs', '-oinit-source', 'usr/share/initramfs-tools/init'], cwd=work, check=True)
    init = (work / 'init-source/usr/share/initramfs-tools/init').read_bytes()
    anchor = b'mount -n -o move /run ${rootmnt}/run'
    if init.count(anchor) != 1:
        raise ValueError('unexpected Debian initramfs-tools entrypoint')
    init = init.replace(anchor, b'mkdir -p /run/systemd/system\nln -sf /dev/null /run/systemd/system/serial-getty@ttyS0.service\n' + anchor)
    with (work / 'iso/live/initrd.img').open('rb') as source, dest.open('xb') as output:
        shutil.copyfileobj(source, output)
        output.write(bytes(-output.tell() % 4))
        output.write(gzip.compress(archive([('init', init, 0o100755)]), mtime=0))


def fetch(work, name, url):
    if not (work / name).is_file():
        subprocess.run(['curl', '-fLsS', '--retry', '3', '--retry-all-errors', '--max-time', '1800', '-o', name + '.part', url], cwd=work, check=True)
        (work / (name + '.part')).rename(work / name)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--output', type=Path, required=True)
    parser.add_argument('--qemu', required=True)
    parser.add_argument('--sevenzip', required=True)
    parser.add_argument('--gpg', default='gpg')
    parser.add_argument('--iso-url', default=f'{BASE}/{ISO}')
    parser.add_argument('--resume', action='store_true', help='reuse the completed private build, recheck provenance and rerun acceptance')
    args = parser.parse_args()
    dest = args.output.resolve()
    work = dest / 'work'
    stage = work / 'stage'
    evidence = dest / 'evidence'
    for name in ['root.ext4', 'kernel', 'initrd']:
        if (dest / name).exists():
            raise FileExistsError(dest / name)
    for folder in [stage, work / 'gpg', evidence]:
        folder.mkdir(exist_ok=True, parents=True)
    if not args.resume and shutil.disk_usage(dest).free < 24 * 2**30:
        raise OSError('need 24 GiB free on the private output volume')
    for name in ['SHA512SUMS', 'SHA512SUMS.sign']:
        fetch(work, name, f'{BASE}/{name}')
    fetch(work, 'role.asc', f'https://keyring.debian.org/pks/lookup?op=get&search=0x{KEY}')
    gpg = [args.gpg, '--homedir', str(work / 'gpg'), '--batch']
    subprocess.run(gpg + ['--import', 'role.asc'], check=True, cwd=work)
    sig = subprocess.check_output(gpg + ['--status-fd', '1', '--verify', 'SHA512SUMS.sign', 'SHA512SUMS'], cwd=work)
    if f'[GNUPG:] VALIDSIG {KEY} '.encode() not in sig:
        raise ValueError('unexpected image signing key')
    (evidence / 'signature.txt').write_bytes(sig)
    for filename in ['SHA512SUMS', 'SHA512SUMS.sign', 'role.asc']:
        shutil.copyfile(work / filename, evidence / filename)
    fetch(work, ISO, args.iso_url)
    source_hash = digest(work / ISO, 'sha512')
    if f'{source_hash}  {ISO}' not in (work / 'SHA512SUMS').read_text().splitlines():
        raise ValueError('ISO checksum mismatch')
    subprocess.run([args.sevenzip, 'x', '-y', ISO, '-oiso', 'live/filesystem.squashfs', 'live/initrd.img', 'live/vmlinuz'], check=True, cwd=work)
    live = work / 'iso/live'
    qemu = [args.qemu, '-no-user-config', '-machine', 'q35,accel=tcg', '-cpu', 'max', '-smp', '4', '-m', '4096', '-nic', 'none', '-vga', 'std', '-display', 'none', '-monitor', 'none', '-no-reboot']
    buildlog = evidence / 'build.log'
    if not args.resume:
        with (stage / 'root.ext4').open('xb') as disk:
            if os.name == 'nt':
                subprocess.run(['fsutil', 'sparse', 'setflag', str(stage / 'root.ext4')], check=True)
            disk.truncate(12 * 2**30)
        with (work / 'builder.initrd').open('wb') as ram, (live / 'initrd.img').open('rb') as original:
            shutil.copyfileobj(original, ram)
            ram.write(bytes(-ram.tell() % 4))
            ram.write(payload())
        subprocess.run(qemu + ['-kernel', 'iso/live/vmlinuz', '-initrd', 'builder.initrd', '-append', 'rdinit=/cloudos-build console=ttyS0,115200 panic=1', '-serial', f'file:{buildlog}', '-drive', 'file=stage/root.ext4,if=none,id=fresh,format=raw', '-device', 'virtio-blk-pci,drive=fresh,serial=DEBIAN-QA-NEW', '-drive', 'file=iso/live/filesystem.squashfs,if=virtio,format=raw,readonly=on'], cwd=work, check=True, timeout=3600)
    buildtext = buildlog.read_text(errors='replace')
    for marker in ['BUILD_COMPLETE', 'losetup from util-linux', 'blkid from util-linux', *(f'INITRD_MODULE={RELEASE}/{module}' for module in MODULES)]:
        if marker not in buildtext:
            raise ValueError(f'{buildlog}: missing {marker}')
    shutil.copyfile(live / 'vmlinuz', stage / 'kernel')
    scratch = stage / 'initrd.next'
    desktop_initrd(work, scratch, args.sevenzip)
    scratch.replace(stage / 'initrd')
    accept(qemu, args.qemu, dest, stage, evidence, source_hash)


def accept(qemu, executable, dest, stage, evidence, source_hash):
    bootids = set()
    previous = 'none'
    overlay = stage / 'acceptance.qcow2'
    if overlay.exists():
        raise FileExistsError(f'{overlay}: retain or remove the prior private acceptance overlay before retrying')
    img = Path(executable).with_name('qemu-img.exe' if os.name == 'nt' else 'qemu-img')
    subprocess.run([img, 'create', '-f', 'qcow2', '-F', 'raw', '-b', 'root.ext4', overlay.name], cwd=stage, check=True)
    for number, (device, interface, mode) in enumerate([('/dev/vda', 'virtio', 'persist'), ('/dev/sda', 'ide', 'persist')], 1):
        log = evidence / f'boot{number}.log'
        instance = 'd13debd013debd013debd013debd0001'
        cmdline = ARGS.format(device=device, instance=instance, mode=mode)
        subprocess.run(qemu + ['-kernel', 'kernel', '-initrd', 'initrd', '-append', cmdline, '-serial', f'file:{log}', '-drive', f'file={overlay.name},if={interface},format=qcow2'], check=True, cwd=stage, timeout=600)
        text = log.read_text(errors='replace')
        for marker in [f'INSTANCE={instance}', f'MODE={mode}', 'DISTRO=Debian GNU/Linux', 'uid=1000(desktop)', 'Openbox', '"Debian Desktop"', 'dimensions:', 'GRAPHICAL_SESSION_OK', 'Power down']:
            if marker not in text:
                raise ValueError(f'{log}: missing {marker}')
        current = re.search(r'BOOT_ID=([a-f0-9-]{36})', text)[1]
        if f'PREVIOUS_MARKER={previous}' not in text or f'CURRENT_MARKER={current}' not in text:
            raise ValueError('persistent marker chain mismatch')
        bootids.add(current)
        previous = current
    if len(bootids) != 2:
        raise ValueError('expected two distinct boots')
    overlay.unlink()
    manifest = {'source': f'{BASE}/{ISO}', 'sha512_iso': source_hash, 'signer': KEY, 'kernel': RELEASE, 'cmdline': ARGS, 'sha256': {name: digest(stage / name) for name in ['root.ext4', 'kernel', 'initrd']}}
    (evidence / 'manifest.json').write_text(json.dumps(manifest, indent=2) + '\n')
    for name in manifest['sha256']:
        if (dest / name).exists():
            if not (dest / name).samefile(stage / name):
                raise FileExistsError(dest / name)
        else:
            (stage / name).rename(dest / name)
    print(f'Verified two boots: {dest}', flush=True)


if __name__ == '__main__':
    main()
