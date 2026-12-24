"""Read-only offline consistency audit of a stopped desktop QA trial; logs to stdout."""

import argparse
import contextlib
import ctypes
import gzip
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import uuid

from build import archive


HERE = Path(__file__).resolve().parent
REPO = HERE.parents[3]
DESKTOP = REPO / '.tmp/linux-desktops/debian'
DEFAULT_QEMU = REPO / '.tmp/layerboot-tools/qemu-2025/qemu-system-x86_64.exe'


def drive(path, name):
    block = {'driver': 'raw', 'node-name': name, 'read-only': True,
             'file': {'driver': 'file', 'filename': str(path.resolve()), 'read-only': True}}
    return ['-blockdev', json.dumps(block), '-device', f'virtio-blk-pci,drive={name}']


def inputs(trial):
    if any(trial.glob('*.lck')):
        raise ValueError('VMware lock present; shut down the trial before auditing')
    disk = trial / 'disk.raw'
    if disk.is_symlink() or not disk.is_file():
        raise ValueError('expected an ordinary disk.raw file')
    ids = json.loads((trial / 'ids.json').read_bytes())
    return disk, {key: str(uuid.UUID(ids[key])) for key in ('part', 'fs')}


@contextlib.contextmanager
def deny_writers(disk):
    if os.name != 'nt':
        raise OSError('this runner requires Windows read-only file sharing')
    from ctypes import wintypes
    api = ctypes.WinDLL('kernel32', use_last_error=True)
    open_file = api.CreateFileW
    open_file.argtypes = (wintypes.LPCWSTR, wintypes.DWORD, wintypes.DWORD, ctypes.c_void_p,
                          wintypes.DWORD, wintypes.DWORD, wintypes.HANDLE)
    open_file.restype = wintypes.HANDLE
    api.CloseHandle.argtypes = (wintypes.HANDLE,)
    handle = open_file(str(disk), 0x80000000, 1, None, 3, 0x80, None)
    if handle == ctypes.c_void_p(-1).value:
        raise ctypes.WinError(ctypes.get_last_error())
    try:
        yield
    finally:
        api.CloseHandle(handle)


def guest(work, qemu, desktop, script, target):
    image = work / 'audit.initrd'
    init = (HERE / 'fsck_init.sh').read_bytes()
    with image.open('wb') as output, (desktop / 'initrd').open('rb') as original:
        shutil.copyfileobj(original, output)
        output.write(bytes(-output.tell() % 4))
        output.write(gzip.compress(archive([('audit-init', init, 0o100755), ('audit.sh', script, 0o100755)]), mtime=0))
    return [qemu, '-no-user-config', '-nodefaults', '-machine', 'q35,accel=tcg', '-cpu', 'max', '-m', '1024',
            '-smp', '2', '-nic', 'none', '-display', 'none', '-monitor', 'none', '-no-reboot', '-serial', 'stdio',
            '-kernel', desktop / 'kernel', '-initrd', image, '-append', 'rdinit=/audit-init console=ttyS0 panic=1 quiet',
            *drive(desktop / 'root.ext4', 'tools'), *target]


def check(trial, work, qemu, desktop, timeout):
    disk, ids = inputs(trial)
    script = (HERE / 'fsck_pool.sh').read_bytes().replace(b'@PART@', ids['part'].encode()).replace(b'@FS@', ids['fs'].encode())
    with deny_writers(disk):
        command = guest(work, qemu, desktop, script, drive(disk, 'target'))
        result = subprocess.run(command, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, timeout=timeout)
    lines = result.stdout.splitlines()
    if lines.count(b'QA_FSCK_COMPLETE') != 1 or b'QA_CHECK_STOPPED' in lines:
        result.returncode = result.returncode or 1
    return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('trial', type=Path, help='stopped trial directory containing disk.raw and ids.json')
    parser.add_argument('--desktop', type=Path, default=DESKTOP, help='trusted, independent Debian QA tool image directory')
    parser.add_argument('--qemu', type=Path, default=DEFAULT_QEMU)
    parser.add_argument('--timeout', type=int, default=1800)
    args = parser.parse_args()
    with tempfile.TemporaryDirectory(dir=args.desktop, prefix='offline-check-') as work:
        result = check(args.trial.resolve(), Path(work), args.qemu, args.desktop, args.timeout)
    sys.stdout.buffer.write(result.stdout)
    return result.returncode


if __name__ == '__main__':
    sys.exit(main())
