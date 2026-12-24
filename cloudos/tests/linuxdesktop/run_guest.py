"""Run a bounded, networkless UEFI desktop test. Keep serial/QMP/frame evidence, never operate a registered VM."""

import argparse
import hashlib
import json
from pathlib import Path
import shutil
import subprocess
import time

from assemble import IDS, LAB, START, TOOLS, stage_esp
from handoff import read_env


LIVE_FRAME_SHA256 = '1189e6320bf78b9cbef234f4ca76c2d5e931c151095a965cbfabc749d32c5a4a'


def live_return(serial, frame_digest):
    return (b'QA-GRUB fallback cloudos' in serial and b'QA-GRUB once' not in serial
            and frame_digest == LIVE_FRAME_SHA256)


def run(work, name, timeout, fallback, home_child=False):
    evidence=work/name; evidence.mkdir()
    disk=work/('target.vmdk' if home_child else 'disk.raw'); variables=work/'private-vars.fd'
    if not variables.exists():shutil.copyfile(TOOLS/'OVMF_VARS_4M.fd',variables)
    qemu=TOOLS/'qemu-2025/qemu-system-x86_64.exe'
    fmt='vmdk' if home_child else 'raw'
    args=[qemu,'-machine','q35','-accel','tcg,thread=multi','-cpu','max','-m','3072','-smp','4','-no-user-config','-nic','none','-display','none','-vga','std','-serial',f'file:{evidence/"serial.log"}','-qmp','stdio','-no-reboot','-drive',f'if=pflash,format=raw,readonly=on,file={TOOLS/"OVMF_CODE_4M.fd"}','-drive',f'if=pflash,format=raw,file={variables}','-drive',f'if=none,id=system,format={fmt},file={disk}','-device','virtio-blk-pci,drive=system']
    with (evidence/'qmp.log').open('wb') as qlog, (evidence/'qemu.log').open('wb') as err, subprocess.Popen(args,stdin=subprocess.PIPE,stdout=qlog,stderr=err) as proc:
        def send(cmd,**kwargs):proc.stdin.write(json.dumps({'execute':cmd,'arguments':kwargs}).encode()+b'\n');proc.stdin.flush()
        try:
            send('qmp_capabilities');start=time.monotonic();frame=0; returned=False
            while proc.poll() is None:
                elapsed=time.monotonic()-start
                if elapsed>timeout:raise TimeoutError(f'{name}: timeout, inspect {evidence}')
                if elapsed >= frame+3:
                    last=evidence/f'frame-{frame:04}.png'
                    if fallback and not home_child and last.is_file() and live_return((evidence/'serial.log').read_bytes(),hashlib.sha256(last.read_bytes()).hexdigest()):
                        shutil.copyfile(last,evidence/'return.png');send('quit');proc.wait(8);returned=True;break
                    if fallback and home_child and (evidence/'screen-reviewed').is_file():
                        serial=(evidence/'serial.log').read_bytes()
                        if b'QA-GRUB fallback cloudos' not in serial or b'QA-GRUB once' in serial:raise ValueError('not the normal return path')
                        send('system_powerdown');proc.wait(90);returned=True;break
                    send('screendump',filename=str(evidence/f'frame-{int(elapsed):04}.png'),format='png');frame=int(elapsed)
                if (not fallback and not (evidence/'desktop.png').exists() and (evidence/'serial.log').is_file()
                    and b'GRAPHICAL_SESSION_OK' in (evidence/'serial.log').read_bytes()):
                    send('screendump',filename=str(evidence/'desktop.png'),format='png')
                time.sleep(.25)
        finally:
            if proc.poll() is None:
                try:send('quit');proc.wait(5)
                except (OSError,subprocess.TimeoutExpired):proc.kill();proc.wait(5)
    if proc.returncode:raise RuntimeError(f'QEMU returned {proc.returncode}: {evidence}')
    if fallback and not returned:raise RuntimeError('no verified CloudOS Live return screen')
    if not home_child:
        from pyfatfs.PyFatFS import PyFatFS
        with PyFatFS(str(disk),offset=START*512,read_only=True) as esp:
            if read_env(esp.readbytes('EFI/BOOT/grubenv')):raise RuntimeError('one-shot selection was not consumed')
    text=(evidence/'serial.log').read_text(errors='replace')
    if not fallback and ('QA-GRUB once ' not in text or 'CLOUDOS_ROOT_REFUSED' in text or 'GRAPHICAL_SESSION_OK' not in text):raise RuntimeError(f'missing graphical session or instance dispatch: {evidence}')


def main():
    parser=argparse.ArgumentParser(description=__doc__);parser.add_argument('trial');parser.add_argument('name');parser.add_argument('--select',choices=IDS);parser.add_argument('--mode',choices=['restore','persist'],default='restore');parser.add_argument('--timeout',type=int,default=210);args=parser.parse_args()
    if not args.trial.isalnum() or not args.name.replace('-','').isalnum():parser.error('invalid trial or evidence name')
    work=LAB/args.trial
    if args.select:stage_esp(work,json.loads((work/'ids.json').read_bytes()),args.select,args.mode,True)
    run(work,args.name,args.timeout,not args.select)


if __name__=='__main__': main()
