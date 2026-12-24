"""Human-reviewed real GUI clicks on a NEW networkless QEMU child, never an existing VM."""

import argparse
from contextlib import ExitStack, contextmanager
import hashlib
import json
import os
from pathlib import Path
import queue
import re
import shutil
import stat
import struct
import subprocess
import sys
import threading
import time
import uuid

from assemble import LAB, TOOLS
from verify_rounds import require_graphics


def fixture_paths(lab, fixture, trial, fmt, usb):
    for name in (fixture, trial):
        if (not re.fullmatch(r'[A-Za-z0-9][A-Za-z0-9_-]{0,63}', name) or
                re.fullmatch(r'CON|PRN|AUX|NUL|(?:COM|LPT)[1-9]', name, re.I)):
            raise ValueError('expected a simple lab directory name')
    if fmt not in ('raw', 'qcow2', 'vmdk'):
        raise ValueError('unsupported parent format')
    source, work = lab/fixture, lab/trial
    if lab.resolve(strict=True) != lab or source.resolve(strict=True) != source or not source.is_dir():
        raise ValueError('fixture must be a real lab directory, not a redirected path')
    if os.path.lexists(work):
        raise ValueError('trial must be new; existing output will not be reused')
    disk, variables = source/f'installed.{fmt}', source/'installed-vars.fd'
    media = source/'usb.raw' if usb else None
    for item in (disk, variables, *((media,) if media else ())):
        try:
            info = item.lstat()
        except FileNotFoundError as error:
            raise ValueError(f'missing required offline export: {item.name}') from error
        if (not stat.S_ISREG(info.st_mode) or info.st_nlink != 1 or item.resolve(strict=True) != item or
                getattr(info, 'st_file_attributes', 0) & stat.FILE_ATTRIBUTE_REPARSE_POINT):
            raise ValueError('require an unlinked, regular fixture file (no aliases or devices)')
    return disk, variables, media, work


@contextmanager
def offline_lease(path):
    import ctypes
    import msvcrt
    from ctypes import wintypes

    create = ctypes.WinDLL('kernel32', use_last_error=True).CreateFileW
    create.argtypes = [wintypes.LPCWSTR, wintypes.DWORD, wintypes.DWORD, wintypes.LPVOID,
                       wintypes.DWORD, wintypes.DWORD, wintypes.HANDLE]
    create.restype = wintypes.HANDLE
    handle = create(str(path), 0x80000000, 1, None, 3, 0, None)
    if handle == wintypes.HANDLE(-1).value:
        raise OSError(f'cannot hold read-only offline export {path.name}: {ctypes.WinError(ctypes.get_last_error())}')
    with os.fdopen(msvcrt.open_osfhandle(handle, os.O_RDONLY | os.O_BINARY), 'rb') as stream:
        yield stream


def validate_parent(path, fmt):
    with path.open('rb') as stream:
        header = stream.read(512)
        if len(header) != 512:
            raise ValueError('short disk image')
        if fmt == 'raw':
            if stream.read(8) != b'EFI PART':
                raise ValueError('expected a 512-sector raw GPT disk')
        elif fmt == 'qcow2':
            magic, version, backing, size = struct.unpack_from('>4sIQI', header)
            if (magic != b'QFI\xfb' or version not in (2, 3) or backing or size or
                    (version == 3 and struct.unpack_from('>Q', header, 72)[0] & 4)):
                raise ValueError('require standalone qcow2 without backing or external data file')
            cluster_bits = struct.unpack_from('>I', header, 20)[0]
            start = 72 if version == 2 else struct.unpack_from('>I', header, 100)[0]
            if not 9 <= cluster_bits <= 21 or not (72 if version == 2 else 104) <= start <= (1 << cluster_bits)-8:
                raise ValueError('invalid qcow2 header')
            stream.seek(start)
            extensions = stream.read((1 << cluster_bits) - start)
            pos = 0
            while pos + 8 <= len(extensions):
                kind, length = struct.unpack_from('>II', extensions, pos)
                if (kind, length) == (0, 0):
                    break
                if kind not in (0x6803f857, 0x23852875):
                    raise ValueError('unsupported or external qcow2 extension')
                pos += 8 + ((length + 7) & ~7)
            else:
                raise ValueError('unterminated qcow2 extensions')
        elif fmt == 'vmdk':
            magic, version = struct.unpack_from('<4sI', header)
            offset, sectors = struct.unpack_from('<QQ', header, 28)
            if magic != b'KDMV' or version not in (1, 3) or offset != 1 or not 1 <= sectors <= 128:
                raise ValueError('require a single sparse VMDK with embedded descriptor')
            descriptor = stream.read(sectors*512)
            text = descriptor.rstrip(b'\0').decode('ascii')
            records = [line.strip() for line in text.split('\n') if line.strip() and not line.strip().startswith('#')]
            extents = [line for line in records if not re.fullmatch(r'(?:version|encoding|CID|parentCID|createType|ddb\.[\w.]+)[ \t]*=[ \t]*(?:"[^"\x00-\x1f]*"|[\w.-]+)', line)]
            if (len(descriptor) != sectors*512 or len(extents) != 1 or
                    not re.fullmatch(r'RW +[1-9][0-9]* +SPARSE +"'+re.escape(path.name)+r'"', extents[0]) or
                    [line for line in records if line.startswith('parentCID')] != ['parentCID=ffffffff'] or
                    [line for line in records if line.startswith('createType')] not in (['createType="monolithicSparse"'], ['createType="streamOptimized"'])):
                raise ValueError('refuse VMDK chains, external extents or non-self-contained descriptors')
        else:
            raise ValueError('unsupported parent format')


def drive_path(path):
    return str(path).replace(',', ',,')


def storage_args(transport, child, media):
    device = {'sata':'ide-hd,drive=os,bus=ide.0', 'nvme':'nvme,drive=os,serial=GRIDQATEST'}[transport]
    result = ['-drive', f'if=none,id=os,format=qcow2,file={drive_path(child)}', '-device', device]
    if media:
        result += ['-drive', f'if=none,id=media,format=raw,readonly=on,file={drive_path(media)}',
                   '-device', 'usb-storage,bus=xhci.0,drive=media']
    return result


def guest_keys(qmp, policy, wait=time.sleep):
    def chord(last):
        qmp.send('send-key', keys=[{'type':'qcode','data':key} for key in ('ctrl','alt',last)], **{'hold-time':100})
    if policy == 'vt-cad':
        chord('f2')
        wait(.25)
    elif policy != 'cad':
        raise ValueError('unknown guest keyboard strategy')
    chord('delete')


def click_events(answer, digest, width, height):
    words = answer.split()
    if len(words) != 3 or words[0] != digest or not all(re.fullmatch(r'[0-9]{1,5}', word) for word in words[1:]):
        raise ValueError('require the current frame SHA-256 and integer pixel x y')
    x, y = map(int, words[1:])
    if not (1 < width <= 16384 and 1 < height <= 16384 and x < width and y < height):
        raise ValueError('point outside reviewed frame')
    return [{'type': 'abs', 'data': {'axis': axis, 'value': round(value * 32767 / (extent - 1))}}
            for axis, value, extent in [('x', x, width), ('y', y, height)]]


def verify_guest(log, instance, host, slot, mode, distro):
    log = log.replace('\r', '')
    lines = re.findall(r'^PROC_CMDLINE=(.+)$', log, re.M)
    if len(lines) != 1 or 'CLOUDOS_ROOT_REFUSED' in log:
        raise ValueError('ambiguous or missing post-click userspace command line')
    for key, value in {'cloudos.instance': instance, 'cloudos.host': host, 'cloudos.slot': slot,
                       'cloudos.mode': mode, 'boot': 'cloudos', 'root': 'cloudos'}.items():
        if [word for word in lines[0].split() if word.startswith(key+'=')] != [key+'='+value]:
            raise ValueError('wrong or duplicate '+key)
    for key, value in [('INSTANCE', instance), ('MODE', mode)]:
        if re.findall('^'+key+r'=(\S+)$', log, re.M) != [value]:
            raise ValueError('wrong guest '+key)
    require_graphics(log, distro)


def shutdown_outcome(log):
    events = re.findall(r'(?m)^CLOUDOS_SHUTDOWN_CLEAN (reboot|poweroff)(?: [^\r\n]+)?\r?\n', log)
    return events[0] if len(events) == 1 else ('ambiguous' if events else 'unobserved')


def clean_return(log, resets):
    if ('CLOUDOS_SHUTDOWN_REFUSED' in log or 'CLOUDOS_ROOT_REFUSED' in log or
            'CLOUDOS_SHUTDOWN_CLEAN poweroff' in log or 'GRAPHICAL_SESSION_OK' in log):
        raise ValueError('storage refusal, poweroff or repeated Linux boot; no verified return')
    outcome = shutdown_outcome(log)
    if outcome == 'ambiguous' or resets > 1:
        raise ValueError('ambiguous clean reboot evidence')
    return outcome == 'reboot' and resets == 1


def serial_tail(path, offset):
    with path.open('rb') as stream:
        stream.seek(offset)
        data = stream.read(16 << 20)
    if len(data) == 16 << 20:
        raise ValueError('serial evidence exceeds bound')
    return data


def lines(stream, messages):
    for line in stream:
        messages.put(line)
    messages.put(None)


class Monitor:
    def __init__(self, proc, deadline, log):
        self.proc, self.deadline, self.log = proc, deadline, log
        self.messages = queue.Queue()
        self.seq = self.resets = 0
        threading.Thread(target=lines, args=(proc.stdout, self.messages), daemon=True).start()
        if 'QMP' not in self.receive():
            raise ValueError('missing QMP greeting')
        self.send('qmp_capabilities')

    def receive(self):
        try:
            raw = self.messages.get(timeout=max(0, min(15, self.deadline-time.monotonic())))
        except queue.Empty as error:
            raise TimeoutError('QMP response timed out') from error
        if raw is None:
            raise RuntimeError('QEMU closed its private monitor')
        self.log.write(raw); self.log.flush()
        message = json.loads(raw)
        if message.get('event') == 'RESET':
            self.resets += 1
        return message

    def send(self, name, **args):
        if time.monotonic() >= self.deadline:
            raise TimeoutError('trial deadline expired')
        self.seq += 1
        payload = json.dumps({'execute': name, 'arguments': args, 'id': self.seq}).encode()+b'\n'
        self.log.write(payload); self.log.flush()
        self.proc.stdin.write(payload); self.proc.stdin.flush()
        while True:
            result = self.receive()
            if result.get('id') == self.seq:
                if 'return' not in result:
                    raise ValueError(result)
                return result['return']

    def frame(self, path):
        self.send('screendump', filename=str(path), format='png')
        data = path.read_bytes()
        if not data.startswith(b'\x89PNG\r\n\x1a\n'):
            raise ValueError('not a QEMU PNG')
        return hashlib.sha256(data).hexdigest(), *struct.unpack('>II', data[16:24])


def reviewed_click(qmp, answers, work, stage, instruction, *, review_only=False):
    for attempt in range(60):
        frame = work / f'{stage}-{attempt:02}.png'
        digest, width, height = qmp.frame(frame)
        response = 'SHA256' if review_only else 'SHA256 x y'
        print(f'{instruction}\n{frame}\n{digest} ({width}x{height}). Enter {response}, refresh or abort:', flush=True)
        try:
            answer = answers.get(timeout=max(0, qmp.deadline-time.monotonic()))
        except queue.Empty as error:
            raise TimeoutError('operator review expired') from error
        if answer is None or answer.strip() == 'abort':
            raise ValueError('review aborted')
        if answer.strip() == 'refresh':
            continue
        if review_only:
            if answer.strip() != digest:
                raise ValueError('expected digest of the reviewed return-grid frame')
            if qmp.frame(work / f'{stage}-{attempt:02}-confirm.png')[0] != digest:
                print('Return frame changed; review again.', flush=True)
                continue
            return {'frame': frame.name, 'sha256': digest}
        events = click_events(answer, digest, width, height)
        if qmp.frame(work / f'{stage}-{attempt:02}-before.png')[0] != digest:
            print('Screen changed; no click sent.', flush=True)
            continue
        qmp.send('input-send-event', events=events)
        for down in (True, False):
            qmp.send('input-send-event', events=[{'type':'btn','data':{'button':'left','down':down}}])
        return {'frame': frame.name, 'sha256': digest, 'point': answer.split()[1:]}
    raise TimeoutError('frame review limit reached')


def run(args):
    if not re.fullmatch(r'[a-f0-9]{32}', args.instance) or not int(args.instance, 16):
        raise ValueError('expected registered nonzero Linux instance ID')
    if str(uuid.UUID(args.host)) != args.host or not uuid.UUID(args.host).int or not 60 <= args.timeout <= 1800:
        raise ValueError('invalid PARTUUID or timeout (60..1800 seconds)')
    if not sys.stdin.isatty():
        raise ValueError('interactive frame review requires a terminal')
    if os.name != 'nt':
        raise ValueError('requires Windows offline fixture sharing protection and staged QEMU tools')
    disk, variables, media, work = fixture_paths(LAB, args.fixture, args.trial, args.format, args.usb)
    with ExitStack() as leases:
        for item in filter(None, (disk, variables, media)):
            leases.enter_context(offline_lease(item))
        validate_parent(disk, args.format)
        run_child(args, disk, variables, media, work)


def run_child(args, disk, variables, media, work):
    work.mkdir()
    binary = TOOLS/'qemu-2025'
    child = work/'child.qcow2'
    subprocess.run([binary/'qemu-img.exe','create','-f','qcow2','-F',args.format,'-b',disk,child], check=True, timeout=30)
    shutil.copyfile(variables, work/'vars.fd')
    serial = work/'serial.log'
    command = [binary/'qemu-system-x86_64.exe','-machine','q35','-accel','tcg,thread=multi','-cpu','max','-m','3072','-smp','4',
               '-no-user-config','-nic','none','-display','none','-vga','std','-monitor','none','-qmp','stdio','-serial',f'file:{serial}',
               '-device','qemu-xhci,id=xhci','-device','usb-tablet,bus=xhci.0',
               '-drive',f'if=pflash,format=raw,readonly=on,file={drive_path(TOOLS/"OVMF_CODE_4M.fd")}',
               '-drive',f'if=pflash,format=raw,file={drive_path(work/"vars.fd")}'] + storage_args(args.transport, child, media)
    (work/'launch.json').write_text(json.dumps(list(map(str, command)), indent=2))
    answers = queue.Queue()
    def operator_input():
        while True:
            try: answers.put(input())
            except EOFError:
                answers.put(None); return
    threading.Thread(target=operator_input, daemon=True).start()
    deadline = time.monotonic()+args.timeout
    with (work/'qemu.log').open('wb') as err, (work/'qmp.jsonl').open('wb') as log, subprocess.Popen(command, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=err) as proc:
        offset = cad_offset = None
        try:
            qmp = Monitor(proc, deadline, log)
            first = reviewed_click(qmp, answers, work, 'grid', 'Review actual installed grid; click the intended P3 card Start button.')
            if args.mode == 'persist':
                reviewed_click(qmp, answers, work, 'mode', 'Confirm instance ID; click mode selector.')
                reviewed_click(qmp, answers, work, 'persist', 'Click persist in the open selector.')
            reviewed_click(qmp, answers, work, 'check', f'Confirm ID {args.instance}, mode {args.mode}, and disabled reboot. Click Check.')
            qmp.send('query-status')
            resets, offset = qmp.resets, serial.stat().st_size
            start = reviewed_click(qmp, answers, work, 'start', 'Confirm matching ID, mode and successful check. Click enabled Start and reboot.')
            while time.monotonic() < deadline:
                qmp.send('query-status')
                if cad_offset is None and qmp.resets > resets:
                    data = serial_tail(serial, offset)
                    ready = re.search(rb'(?m)^GRAPHICAL_SESSION_OK\r?\n', data)
                    if ready:
                        cad_offset, cad_resets = offset + ready.end(), qmp.resets
                        if b'CLOUDOS_SHUTDOWN_' in data[ready.end():]:
                            raise ValueError('missed guest reboot window; not sending CAD')
                        verify_guest(data.decode(errors='replace'), args.instance, args.host, args.slot, args.mode, args.distro)
                        guest_keys(qmp, args.return_keys)
                        qmp.frame(work/'after-guest-keys.png')
                elif cad_offset is not None:
                    tail = serial_tail(serial, cad_offset).decode(errors='replace')
                    if clean_return(tail, qmp.resets-cad_resets):
                        returned = reviewed_click(qmp, answers, work, 'return', 'Verify the CURRENT installed grid and same named P3 card, not Linux, Live, login or an error screen. No click.', review_only=True)
                        qmp.send('query-status')
                        tail = serial_tail(serial, cad_offset).decode(errors='replace')
                        if not clean_return(tail, qmp.resets-cad_resets):
                            raise ValueError('return evidence changed')
                        (work/'click-result.json').write_text(json.dumps({'instance':args.instance,'host':args.host,'slot':args.slot,'mode':args.mode,'distro':args.distro,'serialOffset':offset,'cadOffset':cad_offset,'returnKeys':args.return_keys,'grid':first,'start':start,'returnGrid':returned,'scope':'operator-reviewed grid to Linux; guest CAD clean reboot to installed grid'}, indent=2))
                        return
                time.sleep(.1)
            raise TimeoutError('missing Linux session, clean guest reboot, reset or reviewed return grid')
        finally:
            if proc.poll() is None:
                proc.kill()
            proc.wait(timeout=10)
            evidence_offset = cad_offset if cad_offset is not None else offset
            outcome = 'unobserved'
            if evidence_offset is not None and serial.is_file():
                outcome = shutdown_outcome(serial_tail(serial, evidence_offset).decode(errors='replace'))
            (work/'shutdown-observation.json').write_text(json.dumps({'returnKeys':args.return_keys, 'serialOffset':evidence_offset, 'cleanShutdown':outcome}, indent=2))


def parser():
    parser = argparse.ArgumentParser(description=__doc__)
    for field in ('fixture','trial','instance','host'): parser.add_argument(field)
    parser.add_argument('--mode', choices=('restore','persist'), required=True)
    parser.add_argument('--slot', choices=('v0','v1'), required=True)
    parser.add_argument('--distro', choices=('ubuntu','debian'), required=True)
    parser.add_argument('--timeout', type=int, default=900)
    parser.add_argument('--format', choices=('raw','qcow2','vmdk'), default='raw')
    parser.add_argument('--transport', choices=('nvme','sata'), default='nvme')
    parser.add_argument('--usb', action='store_true', help='attach fixture/usb.raw read-only')
    parser.add_argument('--return-keys', choices=('cad','vt-cad'), default='cad')
    return parser


if __name__ == '__main__':
    cli = parser()
    args = cli.parse_args()
    try:
        run(args)
    except (OSError, RuntimeError, ValueError, subprocess.SubprocessError) as error:
        cli.exit(1, f'NOT PASSED: {error}\n')
