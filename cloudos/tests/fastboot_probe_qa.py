"""Disposable OVMF BCD dispatch experiment. Never attaches a Windows system disk."""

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

import bcd_lookup_qa as qa


REPO = Path(__file__).resolve().parents[2]
GLOBAL = '8be4df61-93ca-11d2-aa0d-00e098032b8c'
VENDOR = '6d8c0df4-f886-4d46-86b3-ac91710a6392'
POOL = 'a' * 32
CASES = ('alpha', 'bravo', 'cancel', 'tamper', 'double', 'load-failure')
MENU_CASES = ('alpha', 'bravo', 'double')


def option(esp):
    name = 'CloudOSProbe\0'.encode('utf-16-le')
    file = '\\EFI\\CloudOS\\probe.efi\0'.encode('utf-16-le')
    hd = struct.pack('<BBHIQQ16sBB', 4, 1, 42, 1, 2048, (64 << 20) // 512, esp.bytes_le, 2, 2)
    path = hd + struct.pack('<BBH', 4, 4, 4 + len(file)) + file + b'\x7f\xff\x04\x00'
    return struct.pack('<IH', 1, len(path)) + name + path


def variable_dump(path, name):
    log = re.sub(r'\x1b\[[0-9;=]*[A-Za-z]', '', path.read_text(errors='replace'))
    match = re.search(rf":{name}' DataSize = 0x([0-9a-fA-F]+)\s*\n((?:\s*[0-9A-F]{{8}}: [^\n]+\n)+)", log)
    if not match:
        raise RuntimeError(f'missing {name} in {path}')
    data = b''.join(bytes.fromhex(line.split(': ', 1)[1].split('*', 1)[0].replace('-', ' '))
                    for line in match[2].strip().splitlines())
    if len(data) != int(match[1], 16):
        raise RuntimeError(f'incomplete {name}')
    return data


def observe(tools, work, output, case):
    args = [tools / 'qemu-2025/qemu-system-x86_64.exe', '-machine', 'q35,accel=tcg', '-m', '512',
            '-drive', f'if=pflash,format=raw,readonly=on,file={tools / "OVMF_CODE_4M.fd"}',
            '-drive', 'if=pflash,format=raw,file=vars.fd', '-drive', 'if=ide,format=raw,file=disk.raw',
            '-nic', 'none', '-display', 'none', '-serial', 'file:serial.log', '-qmp', 'stdio', '-no-reboot']
    serial = work / 'serial.log'
    serial.unlink(missing_ok=True)
    with (output / 'qmp.jsonl').open('xb') as log, (output / 'stderr.txt').open('xb') as err, subprocess.Popen(
            args, cwd=work, stdin=subprocess.PIPE, stdout=log, stderr=err) as proc:
        def send(command, **arguments):
            proc.stdin.write(json.dumps({'execute': command, 'arguments': arguments}).encode() + b'\n')
            proc.stdin.flush()

        def wait_marker(marker, limit):
            deadline = time.monotonic() + limit
            while time.monotonic() < deadline:
                if serial.exists() and marker in serial.read_bytes():
                    return
                if proc.poll() is not None:
                    break
                time.sleep(0.1)
            if proc.poll() is None:
                send('screendump', filename=str(output / 'timeout.png'), format='png')
                send('human-monitor-command', **{'command-line': 'info registers'})
                time.sleep(0.3)
            raise RuntimeError(f'missing {marker!r}, see {output}')

        try:
            send('qmp_capabilities')
            if case != 'replay':
                wait_marker(b'Isolated BCD probe', 22)
                send('send-key', keys=[{'type': 'qcode', 'data': 'esc' if case == 'cancel' else 'ret'}])
                if case == 'double':
                    time.sleep(0.2)
                    send('send-key', keys=[{'type': 'qcode', 'data': 'ret'}])
            if case in MENU_CASES:
                wait_marker(b'CLOUDOS_PROBE_CONSUMED', 18)
                for delay in (3, 6):
                    time.sleep(3)
                    send('screendump', filename=str(output / f'frame-{delay}.png'), format='png')
                time.sleep(0.3)
                send('quit')
            else:
                wait_marker(b'CLOUDOS_PROBE_STOP', 20)
            if proc.wait(timeout=5) != 0:
                raise RuntimeError('unexpected OVMF exit')
        finally:
            if proc.poll() is None:
                proc.kill()
                proc.wait(timeout=5)
            if serial.exists():
                shutil.copyfile(serial, output / 'serial.txt')
    saved = serial.read_bytes()
    if b'Boot7E03 "CloudOSProbe"' not in saved or b'"error"' in (output / 'qmp.jsonl').read_bytes():
        raise RuntimeError('missing BootCurrent dispatch or QMP command failed')
    if case in MENU_CASES:
        if saved.count(b'CLOUDOS_PROBE_CONSUMED') != 1 or b'CLOUDOS_PROBE_STOP' in saved:
            raise RuntimeError('missing or repeated EFI dispatch')
        for delay in (3, 6):
            if not (output / f'frame-{delay}.png').is_file():
                raise RuntimeError('guest screen capture missing')
    if case == 'load-failure' and (saved.count(b'CLOUDOS_PROBE_CONSUMED') != 1 or not re.search(
            rb'CLOUDOS_PROBE_CONSUMED\s+CLOUDOS_PROBE_STOP\s+(LoadError|Unsupported)\s*$', saved)):
        raise RuntimeError('expected a failed load after ticket consumption')
    reason = {'cancel': b'Cancelled', 'replay': b'InvalidPermit', 'tamper': b'TargetChanged'}.get(case)
    if reason and (reason not in saved or b'CLOUDOS_PROBE_CONSUMED' in saved):
        raise RuntimeError(f'expected rejection {reason!r}')


def execute(case, tools, binaries, evidence, fixtures):
    output = evidence / case
    output.mkdir()
    with tempfile.TemporaryDirectory() as scratch:
        work = Path(scratch)
        root = work / 'esp'
        windows = Path(os.environ['SystemRoot'])
        qa.assets(root, windows, windows / 'Boot/EFI/bootmgfw.efi')
        pool = root / 'EFI/CloudOS/Instances' / POOL
        pool.mkdir()
        alpha, bravo = pool / ('1' * 32), pool / ('2' * 32)
        (root / qa.INSTANCE).rename(alpha)
        shutil.copytree(alpha, bravo)
        for dest, label in [(alpha, 'ALPHA'), (bravo, 'BRAVO'), (root / qa.FIXED, 'GLOBAL')]:
            shutil.copyfile(fixtures / label, dest / 'BCD')
        target = bravo if case == 'bravo' else alpha
        if case == 'load-failure':
            (target / 'bootmgfw.efi').write_bytes(b'MZ-invalid-qa-fixture')
        esp = uuid.uuid4()
        permit = bytes.fromhex(qa.run(binaries / 'fastboot-probe.exe', output / 'ledger', POOL, target.name,
                                      esp.bytes_le.hex(), target).decode().strip())
        digest = hashlib.sha256(permit).digest()
        (root / 'EFI/CloudOS/probe.bin').write_bytes(permit)
        shutil.copyfile(binaries / 'selector.efi', root / 'EFI/CloudOS/probe.efi')
        if case == 'tamper':
            shutil.copyfile(fixtures / 'GLOBAL', target / 'BCD')
        commands = ['@echo -off', 'fs0:', 'dmpstore BootOrder',
                    f'setvar Boot7E03 -guid {GLOBAL} -nv -bs -rt =H{option(esp).hex()}',
                    f'setvar CloudOSProbe -guid {VENDOR} -nv -bs -rt =H01{digest.hex()}',
                    f'setvar BootNext -guid {GLOBAL} -nv -bs -rt =H037E',
                    f'dmpstore CloudOSProbe -guid {VENDOR}', 'dmpstore BootNext', 'reset -s']
        (root / 'startup.nsh').write_bytes(('\r\n'.join(commands) + '\r\n').encode())
        qa.make_disk(work, esp)
        shutil.copyfile(tools / 'OVMF_VARS_4M.fd', work / 'vars.fd')
        setup = output / 'setup'
        setup.mkdir()
        qa.boot(tools, work, setup, preparing=True)
        before = setup / 'serial.txt'
        if variable_dump(before, 'CloudOSProbe') != b'\x01' + digest or variable_dump(before, 'BootNext') != b'\x03\x7e':
            raise RuntimeError('wrong initial permit or selector')
        observe(tools, work, output, case)
        if case in CASES:
            replay = output / 'replay'
            replay.mkdir()
            with qa.PyFatFS(str(work / 'disk.raw'), offset=2048*512) as volume:
                script = ['@echo -off', 'dmpstore BootOrder', f'dmpstore CloudOSProbe -guid {VENDOR}',
                          f'setvar BootNext -guid {GLOBAL} -nv -bs -rt =H037E', 'reset -s']
                volume.writebytes('startup.nsh', ('\r\n'.join(script) + '\r\n').encode())
            audit = output / 'audit'
            audit.mkdir()
            qa.boot(tools, work, audit, preparing=True)
            after = audit / 'serial.txt'
            expected = 3 if case in ('cancel', 'tamper') else 2
            result = variable_dump(after, 'CloudOSProbe')
            qa.run(binaries / 'fastboot-probe.exe', 'result', output / 'ledger', result.hex())
            if result != bytes([expected]) + digest or variable_dump(before, 'BootOrder') != variable_dump(after, 'BootOrder'):
                raise RuntimeError('ticket or BootOrder mismatch across a cold boot')
            observe(tools, work, replay, 'replay')
        print(case, 'probe complete; inspect menu frames separately', flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('binaries', type=Path)
    parser.add_argument('--case', action='append', choices=CASES)
    parser.add_argument('--tools', type=Path, default=REPO / '.tmp/layerboot-tools')
    args = parser.parse_args()
    binaries = args.binaries.resolve()
    evidence = Path(tempfile.mkdtemp(prefix='evidence-', dir=binaries))
    print(evidence, flush=True)
    qa.run('pwsh.exe', '-NoProfile', '-NonInteractive', '-Command',
           '$s=Get-AuthenticodeSignature "$env:SystemRoot/Boot/EFI/bootmgfw.efi"; '
           'if ($s.Status -ne "Valid" -or $s.SignerCertificate.Subject -notmatch "O=Microsoft Corporation,") {exit 1}')
    with tempfile.TemporaryDirectory() as tmp:
        fixtures = Path(tmp)
        for label in ('ALPHA', 'BRAVO', 'GLOBAL'):
            qa.build_store(fixtures / label, label)
        for case in args.case or CASES:
            execute(case, args.tools.resolve(), binaries, evidence, fixtures)


if __name__ == '__main__':
    main()
