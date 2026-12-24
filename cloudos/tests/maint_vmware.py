"""Bounded, offline VMware maintenance smoke. Inspect screenshots before assigning results."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import tempfile
import time


VMRUN = Path('D:/VMWare/vmrun.exe')
SCRATCH = Path('D:/CloudOS-Landist-QA')
GIB = 1 << 30
MIN_FREE = 12 * GIB
MAX_DISK = 5 * GIB


def live_config(iso, name, disk, transport='scsi', vnc_port=None, guest_os='windows9-64'):
    if guest_os not in ('windows9-64', 'debian12-64'):
        raise ValueError('Unsupported QA guestOS')
    values = {
        '.encoding': 'UTF-8', 'config.version': '8', 'virtualHW.version': '20',
        'displayName': name, 'guestOS': guest_os, 'firmware': 'efi',
        'efi.secureBoot.enabled': 'FALSE', 'bios.bootOrder': 'cdrom,hdd' if iso else 'hdd',
        'memsize': '4096', 'numvcpus': '2', 'mainMem.useNamedFile': 'FALSE',
        'mks.enable3d': 'FALSE', 'svga.autodetect': 'TRUE', 'floppy0.present': 'FALSE',
        'ethernet0.present': 'FALSE', 'usb.present': 'FALSE', 'usb_xhci.present': 'FALSE',
        'ehci.present': 'FALSE', 'sound.present': 'FALSE', 'vmci0.present': 'FALSE',
        'sharedFolder.maxNum': '0', 'isolation.tools.copy.disable': 'TRUE',
        'isolation.tools.paste.disable': 'TRUE', 'isolation.tools.dnd.disable': 'TRUE',
        'serial0.present': 'TRUE', 'serial0.fileType': 'file',
        'serial0.fileName': 'serial.log', 'serial0.startConnected': 'TRUE',
        'ulm.disableMitigations': 'TRUE', 'msg.autoAnswer': 'TRUE',
    }
    if vnc_port is not None:
        if not 5900 <= vnc_port <= 5999:
            raise ValueError('QA VNC port must be within 5900-5999')
        values.update({'RemoteDisplay.vnc.enabled': 'TRUE', 'RemoteDisplay.vnc.port': str(vnc_port),
                       'RemoteDisplay.vnc.ip': '127.0.0.1'})
    if iso is not None:
        source = iso.as_posix()
        if any(character in source for character in '\r\n"|'):
            raise ValueError('Unsafe ISO path for a VMX file')
        values.update({'sata0.present': 'TRUE', 'sata0:0.present': 'TRUE',
                       'sata0:0.deviceType': 'cdrom-image', 'sata0:0.fileName': source,
                       'sata0:0.startConnected': 'TRUE'})
    if disk and transport == 'sata':
        values.update({'sata1.present': 'TRUE', 'sata1:0.present': 'TRUE',
                       'sata1:0.fileName': 'target.vmdk', 'disk.EnableUUID': 'TRUE'})
    elif disk:
        values.update({'scsi0.present': 'TRUE', 'scsi0.virtualDev': 'lsilogic',
                       'scsi0:0.present': 'TRUE', 'scsi0:0.fileName': 'target.vmdk',
                       'disk.EnableUUID': 'TRUE'})
    return ''.join(f'{key} = "{value}"\n' for key, value in values.items())


def inventory(stdout):
    header, *entries = stdout.strip().splitlines()
    count = re.fullmatch(r'Total running VMs:\s*(\d+)', header)
    paths = {Path(line.strip()) for line in entries}
    if (not count or len(entries) != int(count[1]) or len(paths) != len(entries)
            or any(not path.is_absolute() or path.suffix.lower() != '.vmx' for path in paths)):
        raise ValueError(f'Unexpected VMware inventory: {stdout!r}')
    return paths


def space_problem(free, disk_bytes):
    if free <= MIN_FREE:
        return 'D: reached the 12 GiB guard (8 GiB reserve plus 4 GiB headroom)'
    if disk_bytes >= MAX_DISK:
        return 'Disposable VMDK reached the 5 GiB growth guard'
    return None


def observation_action(*, protected, finished, boot_disk, stop, problem, expired):
    if protected and not finished:
        return 'wait'
    if protected and finished and boot_disk and not problem and not stop:
        return 'disk-boot'
    return 'stop' if stop or problem or expired else 'wait'


def disk_boot_config(config):
    config = re.sub(r'^\s*(?:sata0[.:][^=]+|bios\.bootOrder|serial0\.fileName)\s*=.*\n?', '', config,
                    flags=re.MULTILINE | re.IGNORECASE)
    return config.rstrip() + '\nbios.bootOrder = "hdd"\nserial0.fileName = "serial-disk.log"\n'


def command(*args, timeout=15):
    return subprocess.run(args, stdin=subprocess.DEVNULL, capture_output=True, text=True,
                          encoding='utf-8', errors='replace', timeout=timeout,
                          creationflags=subprocess.CREATE_NO_WINDOW)


def run(iso, expected, seconds, disk, hold=False, transport='scsi', vnc_port=None):
    iso = iso.resolve(strict=True)
    scratch = SCRATCH.resolve(strict=True)
    if (scratch != SCRATCH or iso.drive.upper() != 'D:' or not iso.is_file()
            or iso.suffix.lower() != '.iso'):
        raise ValueError('Use a finalized ISO and the dedicated scratch root on D:')
    with iso.open('rb') as stream:
        digest = hashlib.file_digest(stream, 'sha256').hexdigest()
    if digest != expected.lower():
        raise ValueError(f'ISO digest mismatch: {digest}')
    problem = space_problem(shutil.disk_usage(scratch).free, 0)
    if problem or (disk and shutil.disk_usage(scratch).free < MIN_FREE + MAX_DISK):
        raise RuntimeError(problem or 'Insufficient headroom for optional disk')
    work = Path(tempfile.mkdtemp(prefix='maint-uefi-', dir=scratch)).resolve()
    vmx = work / 'smoke.vmx'
    target = work / 'target.vmdk'
    notes = {'iso': str(iso), 'sha256': digest, 'deadline_seconds': seconds,
             'scratch': str(work), 'vmdk': str(target) if disk else None, 'screenshots': [],
             'disk_transport': transport if disk else None,
             'max_vmdk_bytes_seen': 0, 'min_d_free_bytes_seen': shutil.disk_usage(work).free}
    print(work, flush=True)

    def vmrun(*args, timeout=15, required=True):
        try:
            result = command(VMRUN, '-T', 'ws', *args, timeout=timeout)
        except subprocess.TimeoutExpired:
            with (work / 'vmrun.txt').open('a', encoding='utf-8') as log:
                print(f'{time.strftime("%H:%M:%S")} {args} -> timed out after {timeout}s', file=log)
            raise
        with (work / 'vmrun.txt').open('a', encoding='utf-8') as log:
            print(f'{time.strftime("%H:%M:%S")} {args} -> {result.returncode}', file=log)
            log.write(result.stdout + result.stderr)
        if required and result.returncode:
            raise RuntimeError(f'vmrun {args[0]}: {result.stdout}{result.stderr}'.strip())
        return result

    def running():
        return inventory(vmrun('list').stdout)

    before = running()
    notes['before'] = sorted(map(str, before))
    started = False
    protected = False
    finished = False
    disk_boot = False

    def stop_owned(phase):
        if vmx not in running():
            return
        try:
            vmrun('stop', vmx, 'soft', timeout=15, required=False)
        except subprocess.TimeoutExpired:
            pass
        if vmx in running():
            vmrun('stop', vmx, 'hard', timeout=20)
            notes.setdefault('hard_stop_phases', []).append(phase)

    try:
        if disk:
            created = command(VMRUN.with_name('vmware-vdiskmanager.exe'), '-c', '-s', '128GB',
                              '-a', 'lsilogic', '-t', '0', target, timeout=25)
            (work / 'vdiskmanager.txt').write_text(created.stdout + created.stderr, encoding='utf-8')
            if created.returncode or not target.is_file() or not 0 < target.stat().st_size < 64 << 20:
                raise RuntimeError('128 GiB growable disk creation failed; see vdiskmanager.txt')
        with vmx.open('x', encoding='utf-8') as stream:
            stream.write(live_config(iso, work.name, disk, transport, vnc_port))
        started = True
        vmrun('start', vmx, 'gui', timeout=35)
        deadline = time.monotonic() + seconds
        next_screen = time.monotonic()
        reported_guard = None
        while True:
            free = shutil.disk_usage(work).free
            grown = target.stat().st_size if disk else 0
            notes['max_vmdk_bytes_seen'] = max(notes['max_vmdk_bytes_seen'], grown)
            notes['min_d_free_bytes_seen'] = min(notes['min_d_free_bytes_seen'], free)
            problem = space_problem(free, grown)
            stop = (work / 'stop.request').is_file()
            expired = time.monotonic() >= deadline
            if (hold and not disk_boot and not protected and not (problem or stop or expired)
                    and free >= MIN_FREE + MAX_DISK and (work / 'write.request').is_file()
                    and not (work / 'write.finished').exists()):
                protected = True
                (work / 'write.ready').touch(exist_ok=False)
                notes['write_hold_acknowledged'] = True
                print('WRITE HOLD ACTIVE: no automatic power-off until write.finished', flush=True)
            finished = protected and (work / 'write.finished').is_file()
            action = observation_action(protected=protected, finished=finished,
                                        boot_disk=not disk_boot and (work / 'disk-boot.request').is_file(),
                                        stop=stop, problem=problem, expired=expired)
            if problem and protected and not finished and reported_guard != problem:
                print(f'WARNING: {problem}; write hold prevents automatic power-off', flush=True)
                notes['write_hold_warning'] = reported_guard = problem
            if action == 'stop':
                notes['outcome'] = (problem or ('Operator requested shutdown' if stop
                                                else 'Deadline reached; no pass inferred'))
                break
            if action == 'disk-boot':
                notes['write_finished_by_operator'] = True
                stop_owned('live-after-install')
                if vmx in running() or (work / 'target.vmdk.lck').exists():
                    raise RuntimeError('VM or disk still locked; refusing to change boot media')
                shutil.copyfile(vmx, work / 'live.vmx.txt')
                if (work / 'vmware.log').is_file():
                    shutil.copyfile(work / 'vmware.log', work / 'vmware-live.txt')
                vmx.write_text(disk_boot_config(vmx.read_text(encoding='utf-8')), encoding='utf-8')
                vmrun('start', vmx, 'gui', timeout=35)
                disk_boot = True
                protected = finished = False
                notes['disk_boot_attempted'] = True
                deadline = time.monotonic() + seconds
                next_screen = time.monotonic()
                print('Disk-only boot started; ISO detached', flush=True)
                continue
            if time.monotonic() >= next_screen:
                if vmx not in running():
                    notes['outcome'] = 'Guest powered off'
                    break
                screen = work / f'screen-{len(notes["screenshots"]):02d}.png'
                try:
                    captured = vmrun('captureScreen', vmx, screen, timeout=4, required=False)
                    if captured.returncode == 0 and screen.is_file():
                        notes['screenshots'].append(screen.name)
                except subprocess.TimeoutExpired:
                    pass
                next_screen = time.monotonic() + 12
            time.sleep(1)
    except BaseException as error:
        notes['outcome'] = str(error)
        raise
    finally:
        try:
            if started and not (protected and not finished):
                stop_owned('disk-observation' if disk_boot else 'live-observation')
            after = running()
            notes['after'] = sorted(map(str, after))
            notes['owned_vm_stopped'] = vmx not in after
            if vmx in after and protected and not finished:
                print(f'Write hold: VM left running for operator recovery: {vmx}', flush=True)
            elif vmx in after:
                raise RuntimeError(f'Disposable VM still running: {vmx}')
        finally:
            receipt = work / 'run.json'
            receipt.write_text(json.dumps(notes, indent=2) + '\n', encoding='utf-8')
            print(receipt, flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('iso', type=Path)
    parser.add_argument('--sha256', required=True)
    parser.add_argument('--seconds', type=int, default=180, help='Observation deadline (30-600 seconds)')
    parser.add_argument('--disk', action='store_true', help='Attach a fresh single growable 128 GiB VMDK')
    parser.add_argument('--transport', choices=['scsi', 'sata'], default='scsi', help='Test disk controller')
    parser.add_argument('--hold', action='store_true', help='Allow a write.request/write.ready handshake; requires --disk')
    parser.add_argument('--vnc-port', type=int, help='Expose the guest console on 127.0.0.1 only (5900-5999) for scripted clicks')
    args = parser.parse_args()
    if os.name != 'nt' or not re.fullmatch(r'[0-9a-fA-F]{64}', args.sha256) or not 30 <= args.seconds <= 600:
        parser.error('Requires Windows, a 64-character SHA-256, and a deadline of 30–600 seconds')
    if args.hold and not args.disk:
        parser.error('--hold requires --disk')
    run(args.iso, args.sha256, args.seconds, args.disk, args.hold, args.transport, args.vnc_port)


if __name__ == '__main__':
    main()
