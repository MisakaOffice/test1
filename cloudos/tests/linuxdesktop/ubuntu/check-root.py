"""Prepare a NEW independently verified immutable release; never edit the source."""
import argparse
import json
from pathlib import Path
import shutil
import struct
import subprocess
import tempfile

from build import CMDLINE, digest, seed


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for option in ['qemu', 'source', 'output']:
        parser.add_argument('--' + option, type=Path, required=True)
    args = parser.parse_args()
    source, dest, qemu = args.source.resolve(), args.output.resolve(), args.qemu.resolve()
    if dest.exists():
        raise FileExistsError(dest)
    work = Path(tempfile.mkdtemp(prefix='ubuntu-offline-', dir=dest.parent))
    print('Private work:', work, flush=True)
    stage = work / 'stage'
    stage.mkdir()
    for name in ['kernel', 'initrd', 'initrd-tools.log']:
        shutil.copyfile(source / name, stage / name)
    subprocess.run([qemu / 'qemu-img.exe', 'convert', '-f', 'raw', '-O', 'raw', str(source / 'root.ext4'), str(stage / 'root.ext4')], check=True)
    seed(work, 'check.tar', ['check-root.sh', 'probe.sh'])
    base = [qemu / 'qemu-system-x86_64.exe', '-L', qemu / 'share', '-machine', 'q35,accel=tcg', '-cpu', 'max', '-m', '2048',
            '-smp', '2', '-display', 'none', '-vga', 'std', '-monitor', 'none', '-no-reboot', '-no-user-config', '-nic', 'none']
    bootstrap = 'mount -t proc proc /proc; mount -t sysfs sys /sys; mount -t tmpfs tmpfs /run; mkdir /run/desktop-check; cd /run/desktop-check; tar xf /dev/vdc && exec /bin/bash check-root.sh'
    subprocess.run(base + ['-kernel', str(source / 'kernel'), '-append', f'root=/dev/vda ro console=ttyS0 init=/bin/bash -- -c "{bootstrap}"',
        '-drive', f'file={source / "root.ext4"},if=virtio,format=raw,readonly=on', '-drive', 'file=stage/root.ext4,if=virtio,format=raw',
        '-drive', 'file=check.tar,if=virtio,format=raw,readonly=on', '-serial', 'file:stage/fsck.log'], cwd=work, check=True, timeout=240)
    if b'\nOFFLINE_FSCK_OK\n' not in (stage / 'fsck.log').read_bytes().replace(b'\r', b''):
        raise ValueError('offline e2fsck failed')
    with (stage / 'root.ext4').open('rb') as stream:
        stream.seek(1024)
        header = stream.read(1024)
    state, incompat, orphan = [struct.unpack_from(fmt, header, pos)[0] for fmt, pos in [('<H', 58), ('<I', 96), ('<I', 232)]]
    if state != 1 or incompat & 4 or orphan != 0:
        raise ValueError(f'unsafe ext4 {state=} {incompat=} {orphan=}')
    files = ['root.ext4', 'kernel', 'initrd']
    (stage / 'checksums.json').write_text(json.dumps({name: digest(stage / name) for name in files}, indent=2))
    stage.rename(dest)
    print('SAFE_FOR_COPY:', dest, flush=True)
    subprocess.run(base + ['-kernel', 'kernel', '-initrd', 'initrd', '-append', CMDLINE, '-drive', 'file=root.ext4,format=raw,if=virtio,snapshot=on',
        '-serial', 'file:serial.log'], cwd=dest, check=True, timeout=420)
    log = (dest / 'serial.log').read_bytes().replace(b'\r', b'')
    for marker in [b'PROC_CMDLINE=' + CMDLINE.encode(), b'Openbox', b'("xterm" "XTerm")', b'\nGRAPHICAL_SESSION_OK\n', b'Power down']:
        if marker not in log:
            raise ValueError(f'missing graphical proof: {marker!r}')


if __name__ == '__main__':
    main()
