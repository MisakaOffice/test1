"""Assemble a new disposable GPT on Windows. Never attach a workstation device or an existing VM."""

import argparse
import gzip
import hashlib
import json
import os
from pathlib import Path
import shutil
import struct
import subprocess
import sys
import tempfile
import uuid
import zlib

HERE = Path(__file__).resolve().parent
REPO = HERE.parents[2]
CORE = REPO / 'cloudos/core'
LAB = REPO / '.tmp/linux-desktops'
TOOLS = REPO / '.tmp/layerboot-tools'
sys.path[:0] = [str(HERE.parent), str(HERE / 'grub')]
from landist_private_lan import newc
import handoff

IDS = {'debian': 'a' * 32, 'ubuntu': 'b' * 32}
INPUTS = {'debian': LAB/'debian', 'ubuntu': LAB/'ubuntu-final'}
START = 2048
ESP_SIZE = 64 << 20
POOL_START = START + ESP_SIZE // 512
SIZE = 30 << 30
LIVE = Path('D:/CloudOS-Landist-QA/live-rc09b-dev/cloudos-live-amd64-rc09b-dev.iso')


def data_disk(path, ids):
    last = SIZE // 512 - 1
    entries = bytearray(16384)
    for index, (kind, ident, first, end) in enumerate([
            ('c12a7328-f81f-11d2-ba4b-00a0c93ec93b', ids['esp'], START, POOL_START-1),
            ('0fc63daf-8483-4772-8e79-3d69d8477de4', ids['part'], POOL_START, last-2048)]):
        struct.pack_into('<16s16sQQQ', entries, index*128, uuid.UUID(kind).bytes_le, uuid.UUID(ident).bytes_le, first, end, 0)
    with path.open('xb') as disk:
        subprocess.run(['fsutil','sparse','setflag',path], check=True, capture_output=True)
        disk.seek(SIZE-1);disk.write(b'\0');disk.flush();disk.seek(450); disk.write(b'\xee\xff\xff\xff'+struct.pack('<II',1,last)); disk.seek(510); disk.write(b'\x55\xaa')
        for pos, backup, table in ((1,last,2),(last,1,last-32)):
            block = bytearray(struct.pack('<8s4I4Q16sQ3I',b'EFI PART',65536,92,0,0,pos,backup,34,last-33,uuid.UUID(ids['disk']).bytes_le,table,128,128,zlib.crc32(entries)))
            struct.pack_into('<I',block,16,zlib.crc32(block)); disk.seek(pos*512); disk.write(block); disk.seek(table*512); disk.write(entries)


def initrd(path, helper, output):
    subprocess.run(['go','run','./cmd/cloudos-linuximage','initrd','--source',path,'--helper',helper,'--shutdown',helper.with_name('cloudos-linux-shutdown'),'--out',output],cwd=CORE,env={**os.environ,'GOWORK':'off'},check=True,timeout=90)


def fat(files):
    from pyfatfs.PyFatFS import PyFatFS
    from pyfatfs.PyFat import PyFat
    with tempfile.TemporaryDirectory(dir=LAB) as tmp:
        name = Path(tmp)/'esp'; name.touch(); name.open('r+b').truncate(ESP_SIZE)
        volume=PyFat();volume.mkfs(str(name),PyFat.FAT_TYPE_FAT32,size=ESP_SIZE,label='CLOUDOS EFI');volume.close()
        with PyFatFS(str(name)) as mounted:
            for folder in ('EFI','EFI/BOOT','EFI/CloudOS'): mounted.makedir(folder)
            for path,content in files.items(): mounted.writebytes(path,content)
        return name.read_bytes()


def stage_esp(work, ids, distro, mode, armed, diagnostics=False):
    from pyfatfs.PyFatFS import PyFatFS
    ident=IDS[distro]; prefix='/cloudos-linux/'+ident+'/v0/'
    request=json.dumps({'Manifest':{'InstanceID':ident,'HostPARTUUID':ids['part'],'Files':[prefix+p for p in ('kernel','initrd','root.ext4')]},'Pool':{'PartitionTable':'gpt','PARTUUID':ids['part'],'Filesystem':'ext4','FSUUID':ids['fs']},'Slot':'v0','Mode':mode}).encode()
    with tempfile.TemporaryDirectory(dir=work) as temp:
        output=Path(temp)/'entry'; handoff.render(request,output,None)
        fallback=f'''search --no-floppy --fs-uuid --set=root {ids['fs']}
linux /live/vmlinuz boot=live components live-config.noroot live-config.nottyautologin hostname=cloudos username=tci console=ttyS0,115200 console=tty0
initrd /live/initrd.img
boot
'''.encode()
        menu = (output/'grub.cfg').read_bytes()
        if menu.count(b'console=tty0 ro\n') != 1:raise ValueError('missing unique guest console parameters')
        menu = menu.replace(b'console=tty0 ro\n', b'console=tty0 ro loglevel=3 systemd.mask=serial-getty@ttyS0.service\n')
        files={'EFI/BOOT/BOOTX64.EFI':(LAB/'firmware/esp/EFI/BOOT/BOOTX64.EFI').read_bytes(),'EFI/BOOT/grub.cfg':menu,'EFI/BOOT/grubenv':(output/('armed.grubenv' if armed else 'grubenv')).read_bytes(),'EFI/CloudOS/grub.cfg':fallback}
        if diagnostics:
            from diag import make_diagnostics
            line=b'    initrd '+(prefix+'initrd').encode()+b'\n'
            if menu.count(line)!=1:raise ValueError('missing unique initrd instruction')
            files['EFI/BOOT/diag.gz']=make_diagnostics()
            files['EFI/BOOT/grub.cfg']=menu.replace(line,line[:-1]+b' ($qa_esp)/EFI/BOOT/diag.gz\n').replace(b'    linux ',b'    regexp --set=1:qa_esp \'^\\(([^)]+)\\)\' "$cmdpath"\n    linux ').replace(b'console=tty0 ro ',b'console=tty0 ro systemd.wants=cloudos-gui-diagnostics.service ')
        payload=fat(files)
        with (work/'disk.raw').open('r+b') as dest:
            dest.seek(START*512);dest.write(payload);dest.flush();os.fsync(dest.fileno())
        with PyFatFS(str(work/'disk.raw'),offset=START*512,read_only=True) as esp:
            for path,content in files.items():
                if esp.readbytes(path)!=content:raise ValueError('ESP readback mismatch: '+path)
        (work/'esp-ready').touch()


def populate(work, ids, distros, append=False, refresh=False):
    fixture,=Path(tempfile.gettempdir()).glob('cloudos-userdisk-fixture-*'); ram=fixture/'ram'
    mods,=(ram/'lib/modules').glob('6*/kernel'); files={}
    def copy(name,src):files[name]=(0o100755,src.read_bytes())
    copy('bin/busybox',ram/'bin/busybox.static'); files['bin/sh']=(0o120777,b'busybox')
    population=work/'copy-image';subprocess.run(['go','build','-o',population,HERE/'testdata/populate_linux.go'],check=True,cwd=CORE,env={**os.environ,'GOWORK':'off','GOOS':'linux','GOARCH':'amd64','CGO_ENABLED':'0'},timeout=60);copy('copy-image',population)
    for name in ('sbin/mke2fs','sbin/e2fsck','etc/mke2fs.conf','lib/ld-musl-x86_64.so.1'): copy(name,ram/name)
    for name in ('libblkid.so.1','libcom_err.so.2','libe2p.so.2','libeconf.so.0','libext2fs.so.2','libuuid.so.1','libss.so.2'): copy('usr/lib/'+name,ram/'usr/lib'/name)
    for index,name in enumerate(('virtio_blk','crc16','crc32c_generic','mbcache','jbd2','ext4')):
        copy(f'mods/{index}.ko',next(mods.rglob(name+'.ko')))
    live=LAB/'assembly/cloudos'; live.mkdir(exist_ok=True)
    if not (live/'live/filesystem.squashfs').exists():subprocess.run([TOOLS/'7zip/7z.exe','x','-y',f'-o{live}',LIVE,'live/filesystem.squashfs','live/initrd.img','live/vmlinuz'],check=True,stdout=subprocess.DEVNULL)
    sources=[] if append else [('live/'+name,live/'live'/name) for name in ('vmlinuz','initrd.img','filesystem.squashfs')]
    for distro in distros:
        directory=INPUTS[distro]; patched=work/(distro+('.revised-initrd' if refresh else '.initrd'));initrd(directory/'initrd',LAB/'assembly/cloudos-root',patched)
        parts=[('initrd',patched)] if refresh else [('kernel',directory/'kernel'),('initrd',patched),('root.ext4',directory/'root.ext4')]
        sources += [('cloudos-linux/'+IDS[distro]+'/v0/'+name,file) for name,file in parts]
    script='''#!/bin/sh
set -eu
b=/bin/busybox
trap 'echo QA_POPULATE_FAILURE; $b poweroff -f' EXIT
$b mkdir -p /dev /proc /sys /pool
$b mount -t devtmpfs dev /dev; $b mount -t proc proc /proc; $b mount -t sysfs sys /sys
for mod in /mods/*.ko; do $b insmod "$mod"; done
for retry in 1 2 3 4 5; do test ! -b /dev/vda2 || break; $b sleep 1; done
'''
    if not append:
        script+=f'/sbin/mke2fs -q -F -t ext4 -m 0 -U {ids["fs"]} -E nodiscard,lazy_itable_init=1,lazy_journal_init=1 /dev/vda2\n'
    script+='$b mount -t ext4 /dev/vda2 /pool\n'
    if append:
        script+=f'test "$(/bin/busybox cat /pool/.qa-pool)" = "{uuid.UUID(ids["fs"])}"\n'
    else:
        script+=f'echo "{ids["fs"]}" > /pool/.qa-pool\n'
    args=[]
    for idx,(dst,src) in enumerate(sources):
        size=src.stat().st_size
        if size % 512:
            padded=work/f'source-{idx}.raw';shutil.copyfile(src,padded)
            with padded.open('ab') as out:out.write(bytes(-size%512))
            src=padded
        args+=['-drive',f'if=none,id=src{idx},format=raw,readonly=on,file={src}','-device',f'virtio-blk-pci,drive=src{idx}']
        dev='/dev/vd'+chr(ord('b')+idx); target=dst+'.next' if refresh else dst
        script+=f'$b mkdir -p /pool/{Path(dst).parent.as_posix()}; echo COPY {dst} {size}; /copy-image {dev} /pool/{target} {size}\n'
        if refresh:script+=f'test -f /pool/{dst}; $b mv /pool/{target} /pool/{dst}\n'
    script+='''$b sync; $b umount /pool; /sbin/e2fsck -fn /dev/vda2; echo QA_POPULATED; trap - EXIT; $b poweroff -f\n'''
    files['init']=(0o100755,script.encode());
    for name in list(files):
        for parent in Path(name).parents:
            if str(parent)!='.':files.setdefault(parent.as_posix(),(0o40755,b''))
    bootstrap=work/'bootstrap.gz';bootstrap.write_bytes(gzip.compress(newc([(key,*files[key]) for key in sorted(files)]),compresslevel=1))
    log=work/('refresh.log' if refresh else 'populate-'+distros[0]+'.log' if append else 'populate.log'); qemu=TOOLS/'qemu-2025/qemu-system-x86_64.exe'
    with log.open('wb') as out:
        subprocess.run([qemu,'-machine','q35','-cpu','max','-m','1024','-nodefaults','-nic','none','-display','none','-serial','stdio','-no-reboot','-kernel',fixture/'vmlinuz-virt','-initrd',bootstrap,'-append','console=ttyS0 panic=-1 quiet','-drive',f'if=none,id=dest,format=raw,file={work/"disk.raw"}','-device','virtio-blk-pci,drive=dest',*args],stdout=out,stderr=subprocess.STDOUT,check=True,timeout=1200)
    if b'QA_POPULATED' not in log.read_bytes():raise RuntimeError(f'incomplete population: {log}')


def main():
    parser=argparse.ArgumentParser(description=__doc__);parser.add_argument('name');parser.add_argument('distro',choices=IDS,nargs='+');modes=parser.add_mutually_exclusive_group();modes.add_argument('--append',action='store_true');modes.add_argument('--refresh-initrd',action='store_true');args=parser.parse_args()
    if not args.name.isascii() or not args.name.isalnum() or len(args.distro)!=len(set(args.distro)):parser.error('invalid new trial name or duplicate distro')
    for distro in args.distro:
        for file in ('root.ext4','kernel','initrd'):
            if not (INPUTS[distro]/file).is_file():raise FileNotFoundError(INPUTS[distro]/file)
    work=LAB/args.name
    if args.append or args.refresh_initrd:
        if not (work/'esp-ready').is_file():raise ValueError('not an initialized test disk')
        if any(work.glob('*.lck')):raise ValueError('test disk is in use')
        ids=json.loads((work/'ids.json').read_bytes());populate(work,ids,args.distro,True,args.refresh_initrd)
    else:
        work.mkdir();ids={k:str(uuid.uuid4()) for k in ('disk','esp','part','fs')};(work/'ids.json').write_text(json.dumps(ids));data_disk(work/'disk.raw',ids);populate(work,ids,args.distro);stage_esp(work,ids,args.distro[0],'restore',True)


if __name__=='__main__':main()
