"""Boot only the disposable desktop fixture on Workstation's SATA controller."""

import argparse
import json
from pathlib import Path
import re
import subprocess
import time

from assemble import IDS, LAB, SIZE, START, stage_esp
from handoff import read_env
from maint_vmware import VMRUN, inventory, live_config


def cli(*args):
    return subprocess.run([VMRUN, '-T', 'ws', *args], capture_output=True,
                          encoding='utf-8', errors='replace', timeout=25, check=True).stdout


def run(work, name, distro, mode, deadline, diagnostics=False):
    disk = work/'disk.raw'
    vmx = work/'linux-qa.vmx'
    if work.resolve().parent != LAB.resolve() or not (work/'esp-ready').is_file():
        raise ValueError('only fully initialized desktop QA disks may be used')
    if disk.is_symlink() or disk.stat().st_size != SIZE or any(work.glob('*.lck')):
        raise ValueError('unexpected or already locked disk')
    if vmx.resolve() in {Path(path).resolve() for path in inventory(cli('list'))}:
        raise ValueError('QA VM already running')
    evidence = work/name
    evidence.mkdir()
    desc = work/'target.vmdk'
    if not desc.exists():
        desc.write_text(f'# Disk DescriptorFile\nversion=1\nencoding="UTF-8"\nCID=73fa214c\nparentCID=ffffffff\ncreateType="monolithicFlat"\nRW {SIZE//512} FLAT "disk.raw" 0\nddb.adapterType = "lsilogic"\n', encoding='ascii')
    if not vmx.exists():
        vmx.write_text(live_config(None, 'CloudOS Linux QA '+work.name, True, 'sata', guest_os='debian12-64')+'msg.autoAnswer = "TRUE"\n', encoding='utf-8')
    log = work/'serial.log'
    if log.exists():
        log.rename(evidence/'preceding-serial.log')
    if distro:
        stage_esp(work, json.loads((work/'ids.json').read_bytes()), distro, mode, True, diagnostics)
    started = time.monotonic()
    try:
        cli('start', str(vmx), 'nogui')
        while time.monotonic()-started < deadline:
            text = log.read_bytes() if log.exists() else b''
            if b'CLOUDOS_ROOT_REFUSED' in text or b'Kernel panic' in text:
                raise RuntimeError('guest refused selected root; inspect '+str(log))
            if distro and b'GRAPHICAL_SESSION_OK' in text and not (evidence/'desktop.png').exists():
                try:
                    cli('captureScreen', str(vmx), str(evidence/'desktop.png'))
                except subprocess.CalledProcessError:
                    pass
            if distro and b'Power down' in text:
                for attempt in range(15):
                    if vmx.resolve() not in {Path(p).resolve() for p in inventory(cli('list'))}:break
                    time.sleep(1)
                break
            time.sleep(0.5)
        else:
            raise TimeoutError(str(evidence))
    finally:
        if vmx.resolve() in {Path(p).resolve() for p in inventory(cli('list'))}:
            try:
                cli('captureScreen', str(vmx), str(evidence/'last.png'))
            except subprocess.CalledProcessError:
                pass
            cli('stop', str(vmx), 'hard')
        if log.exists():
            (evidence/'serial.log').write_bytes(log.read_bytes())
    from pyfatfs.PyFatFS import PyFatFS
    with PyFatFS(str(disk), offset=START*512, read_only=True) as esp:
        if read_env(esp.readbytes('EFI/BOOT/grubenv')):raise ValueError('one-shot entry not consumed')
    text=(evidence/'serial.log').read_bytes()
    if b'GRAPHICAL_SESSION_OK' not in text or b'QA-GRUB once ' not in text:
        raise ValueError('no graphical selection evidence')


if __name__ == '__main__':
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument('trial');parser.add_argument('name');parser.add_argument('--select',required=True,choices=IDS)
    parser.add_argument('--mode',choices=('restore','persist'),default='restore');parser.add_argument('--timeout',type=int,default=150)
    parser.add_argument('--diagnostics',action='store_true');args=parser.parse_args()
    if not re.fullmatch('[A-Za-z0-9]+',args.trial) or not re.fullmatch('[A-Za-z0-9-]+',args.name):parser.error('invalid trial or evidence name')
    run(LAB/args.trial,args.name,args.select,args.mode,args.timeout,args.diagnostics)
