"""Offline single-disk QA asset preparation and two-boot evidence checks."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys


HERE = Path(__file__).resolve().parent
REPO = HERE.parents[3]
SOURCE = REPO / '.tmp/gui-native-media/product-rebuild/esp/EFI/CloudOS'
FIRMWARE = REPO / '.tmp/linux-desktops/firmware'
TEMPLATE = HERE / 'grub.cfg.in'
PIN = '78313ff24688c8b2e1d4f4e1eff13236b2bd29b0f76ba749fd7fff4d305a1d94'
HEADER = b'# GRUB Environment Block\n'


def assets(source, output):
    binary = (source / 'grubx64.efi').read_bytes()
    if hashlib.sha256(binary).hexdigest() != PIN:
        raise ValueError('unexpected product-rebuild GRUB binary')
    output.mkdir(parents=True, exist_ok=False)
    boot = output / 'esp/EFI/BOOT'
    boot.mkdir(parents=True)
    (boot / 'BOOTX64.EFI').write_bytes(binary)
    shutil.copyfile(TEMPLATE, output / TEMPLATE.name)


def menu(request):
    run = subprocess.run(['go', 'run', './cmd/cloudos-linux-menu'], cwd=REPO / 'cloudos/core',
                         env={**os.environ, 'GOWORK': 'off'}, input=request, capture_output=True)
    if run.returncode:
        raise ValueError(run.stderr.decode(errors='replace').strip())
    return json.loads(run.stdout)


def fallback(test_path):
    if test_path is None:
        return 'cloudos', 'CloudOS desktop', '/EFI/CloudOS/grub.cfg'
    if not re.fullmatch(r'/EFI/qa-return/[A-Za-z0-9_-]+\.cfg', test_path):
        raise ValueError('test fallback must be /EFI/qa-return/<plain-name>.cfg')
    return 'test', 'QA test fallback (not CloudOS)', test_path


def envblock(value):
    return (HEADER + f'next_entry={value}\n'.encode('ascii')).ljust(1024, b'#')


def read_env(data):
    if len(data) != 1024 or not data.startswith(HEADER):
        raise ValueError('not a 1024-byte GRUB environment block')
    match = re.fullmatch(rb'(?:#[^\n]*\n)*(?:next_entry=([a-z0-9-]*)\n)?#+', data[len(HEADER):])
    if not match:
        raise ValueError('malformed or unexpected GRUB environment')
    return (match[1] or b'').decode('ascii')


def render(request, output, test_path):
    kind, title, path = fallback(test_path)
    entry = menu(request)
    cfg = TEMPLATE.read_text(encoding='ascii')
    for key, value in {'ENTRY_ID': entry['ID'], 'FALLBACK_TITLE': title, 'FALLBACK_KIND': kind,
                       'FALLBACK_PATH': path, 'MENU_ENTRY': entry['Fragment']}.items():
        cfg = cfg.replace('@' + key + '@', value)
    output.mkdir(parents=True, exist_ok=False)
    (output / 'grub.cfg').write_bytes(cfg.encode('ascii'))
    (output / 'entry.json').write_text(json.dumps(entry, indent=2), encoding='ascii')
    (output / 'grubenv').write_bytes(envblock(''))
    (output / 'armed.grubenv').write_bytes(envblock(entry['ID']))


def after_handoff(log, marker):
    _, prefix, body = log.partition('QA-GRUB ')
    if not prefix or not (prefix + body).startswith(marker):
        raise ValueError('missing or unexpected GRUB handoff')
    remaining = (prefix + body)[len(marker):].removeprefix(marker)
    if 'QA-GRUB ' in remaining or re.match(r'[A-Za-z0-9_-]', remaining):
        raise ValueError('multiple or malformed GRUB handoffs')
    return remaining


def verify(entry, first, second, env, kind, witness):
    once = 'QA-GRUB once ' + entry['ID']
    selected = 'QA-GRUB fallback ' + kind
    if not witness.strip() or witness.startswith('QA-GRUB'):
        raise ValueError('require independent evidence from the return target')
    first_tail = after_handoff(first, once)
    command = entry['Fragment'].split('    linux ', 1)[1].split('\n', 1)[0].split()[1:]
    lines = re.findall(r'Kernel command line: ([^\r\n]+)', first_tail)
    if not any([word for word in line.split() if not word.startswith('BOOT_IMAGE=')] == command for line in lines):
        raise ValueError('missing matching Linux kernel command line after selection')
    second_tail = after_handoff(second, selected)
    if 'boot=cloudos' in second:
        raise ValueError('second capture is not an independent default return')
    if witness not in second_tail or read_env(env):
        raise ValueError('missing return-target evidence or next_entry still set')


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest='action', required=True)
    prep = commands.add_parser('assets')
    prep.add_argument('--source', type=Path, default=SOURCE)
    prep.add_argument('--out', type=Path, default=FIRMWARE)
    build = commands.add_parser('render')
    build.add_argument('--request', required=True, type=Path)
    build.add_argument('--out', required=True, type=Path)
    build.add_argument('--test-fallback')
    check = commands.add_parser('verify')
    for name in ('request', 'first', 'second', 'env'):
        check.add_argument('--' + name, required=True, type=Path)
    check.add_argument('--kind', choices=('cloudos', 'test'), required=True)
    check.add_argument('--return-witness', required=True)
    args = parser.parse_args()
    if args.action == 'assets':
        assets(args.source, args.out)
    elif args.action == 'render':
        render(args.request.read_bytes(), args.out, args.test_fallback)
    else:
        verify(menu(args.request.read_bytes()), args.first.read_text(encoding='utf-8', errors='replace'),
               args.second.read_text(encoding='utf-8', errors='replace'), args.env.read_bytes(),
               args.kind, args.return_witness)
        print(f'PASS: one-shot Linux selection, cleared environment, {args.kind} return evidence')


if __name__ == '__main__':
    try:
        main()
    except (ValueError, OSError) as error:
        sys.exit(str(error))
