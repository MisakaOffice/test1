"""Upgrade the two helpers on an isolated COW copy; prove old upper refusal and new binding reuse."""

import argparse
import subprocess

from assemble import IDS, INPUTS, LAB, TOOLS, initrd


def main():
    parser=argparse.ArgumentParser(description=__doc__);parser.add_argument('source');parser.add_argument('output');args=parser.parse_args()
    if not all(s.isascii() and s.isalnum() for s in (args.source,args.output)):parser.error('invalid QA directory')
    import json
    source=LAB/args.source; work=LAB/args.output;work.mkdir()
    if any(source.glob('*.lck')):raise ValueError('source is in use')
    host=json.loads((source/'ids.json').read_bytes())['part']; desktop=INPUTS['ubuntu']
    tools=TOOLS/'qemu-2025'; disk=work/'trial.qcow2'; expanded=work/'initrd'
    subprocess.run([tools/'qemu-img.exe','create','-f','qcow2','-F','raw','-b',source/'disk.raw',disk],check=True)
    initrd(desktop/'initrd',LAB/'assembly/cloudos-root',expanded)
    base=[tools/'qemu-system-x86_64.exe','-machine','q35','-cpu','max','-smp','4','-m','3072','-no-reboot','-nic','none','-vga','std','-display','none','-drive',f'file={disk},if=virtio,format=qcow2','-kernel',desktop/'kernel','-initrd',expanded]
    cmd=f'boot=cloudos root=cloudos cloudos.host={host} cloudos.instance={IDS["ubuntu"]} cloudos.slot=v0 cloudos.mode=persist console=tty0 console=ttyS0,115200 systemd.mask=serial-getty@ttyS0.service'
    rejected=work/'refused.log'
    before=subprocess.Popen(base+['-append',cmd+' panic=1','-serial',f'file:{rejected}'])
    import time
    try:
        end=time.monotonic()+80
        while time.monotonic()<end:
            if rejected.exists() and b'persistent layer has no published root binding' in rejected.read_bytes():break
            if before.poll() is not None:raise RuntimeError('guest quit without refusing unbound layer')
            time.sleep(.5)
        else:raise TimeoutError('no refusal evidence')
    finally:
        if before.poll() is None:before.kill();before.wait(5)
    maintenance=work/'prepare.log'
    script=f'''mount -t proc proc /proc; mount -t sysfs sys /sys; modprobe ext4; test "$(blkid -s PARTUUID -o value /dev/vda2)" = {host} || exit 1; mkdir -p /tmp/pool; mount /dev/vda2 /tmp/pool || exit 1; path=/tmp/pool/cloudos-linux/{IDS['ubuntu']}/persistent; test -d "$path/v0" && test ! -e "$path/before-binding" && mv "$path/v0" "$path/before-binding" && umount /tmp/pool && echo QA_UNBOUND_PRESERVED >/dev/ttyS0; poweroff -f'''
    import gzip
    from assemble import newc
    maintenance_init=work/'maintenance-initrd'
    with desktop.joinpath('initrd').open('rb') as original,maintenance_init.open('xb') as out:
        import shutil
        shutil.copyfileobj(original,out);out.write(bytes(-out.tell()%4));body='#!/bin/sh\nset -eu\nexport PATH=/usr/sbin:/usr/bin:/sbin:/bin\nmkdir -p /dev /sys /proc\nmount -t devtmpfs dev /dev\nexec >/dev/ttyS0 2>&1\nmodprobe virtio_pci; modprobe virtio_blk; sleep 1\n'+script+'\n';out.write(gzip.compress(newc([('qa-prepare',0o100755,body.encode())])))
    subprocess.run(base[:-1]+[maintenance_init,'-append','console=ttyS0 rdinit=/qa-prepare','-serial',f'file:{maintenance}'],timeout=80,check=True)
    if b'QA_UNBOUND_PRESERVED' not in maintenance.read_bytes():raise RuntimeError('unbound work not preserved')
    for idx in (1,2):
        log=work/f'boot{idx}.log';subprocess.run(base+['-append',cmd,'-serial',f'file:{log}'],timeout=220,check=True)
        text=log.read_text(errors='replace');prior='absent' if idx==1 else IDS['ubuntu']
        for marker in ('GRAPHICAL_SESSION_OK','MARKER_PRIOR='+prior,'CLOUDOS_SHUTDOWN_CLEAN poweroff','Power down'):
            if marker not in text:raise RuntimeError(f'{log}: missing {marker}')
    print('PASS: rejected and preserved unbound work; fresh working layer survived reboot and shut down cleanly')


if __name__=='__main__':main()
