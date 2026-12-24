"""Single QA-only VMDK made of an offline pool, disposable ESP and installed CloudOS P3."""

import argparse
import json
from pathlib import Path
import re
import struct
import subprocess
import tempfile
import uuid
import zlib

from assemble import ESP_SIZE, IDS, LAB, POOL_START, SIZE, START, fat, handoff
from maint_vmware import live_config


HOME_START=SIZE//512-2048
HOME_SIZE=(6<<30)//512
TOTAL=HOME_START+HOME_SIZE+2048
LINUX='0fc63daf-8483-4772-8e79-3d69d8477de4'
ESP='c12a7328-f81f-11d2-ba4b-00a0c93ec93b'
PRODUCT=Path('E:/CloudOS-GUI-Native-Media/product-native-v5')


def headers(ids):
    table=bytearray(16384); mbr=bytearray(512)
    mbr[450:462]=b'\xee\xff\xff\xff'+struct.pack('<II',1,TOTAL-1);mbr[510:]=b'\x55\xaa'
    for index,(kind,key,start,end) in enumerate([(ESP,'esp',START,POOL_START-1),(LINUX,'part',POOL_START,HOME_START-1),(LINUX,'home',HOME_START,HOME_START+HOME_SIZE-1)]):
        struct.pack_into('<16s16sQQQ',table,128*index,uuid.UUID(kind).bytes_le,uuid.UUID(ids[key]).bytes_le,start,end,0)
    def header(lba,other,array):
        head=bytearray(512);struct.pack_into('<8s4I4Q16sQ3I',head,0,b'EFI PART',65536,92,0,0,lba,other,34,TOTAL-34,uuid.UUID(ids['disk']).bytes_le,array,128,128,zlib.crc32(table))
        struct.pack_into('<I',head,16,zlib.crc32(head[:92]));return head
    front=mbr+header(1,TOTAL-1,2)+table;front.extend(bytes(START*512-len(front)))
    tail=bytes((2048-33)*512)+table+header(TOTAL-1,1,TOTAL-33)
    return front,tail


def create(trial, out, distro):
    home=LAB/'installed-home';source=LAB/trial;work=LAB/out
    if (home/'root.ext4').stat().st_size!=HOME_SIZE*512 or 'P3_VERIFIED' not in (home/'build.log').read_text(errors='replace').splitlines():raise ValueError('product root not verified')
    if (source/'disk.raw').stat().st_size!=SIZE or any(source.glob('*.lck')):raise ValueError('trial must be stopped')
    ids=json.loads((source/'ids.json').read_bytes());ids['home']=str(uuid.uuid4());work.mkdir()
    front,back=headers(ids);(work/'head.raw').write_bytes(front);(work/'tail.raw').write_bytes(back)
    ident=IDS[distro]; prefix=f'/cloudos-linux/{ident}/v0/'
    req={'Manifest':{'InstanceID':ident,'HostPARTUUID':ids['part'],'Files':[prefix+n for n in ('kernel','initrd','root.ext4')]},'Pool':{'PartitionTable':'gpt','PARTUUID':ids['part'],'Filesystem':'ext4','FSUUID':ids['fs']},'Slot':'v0','Mode':'restore'}
    with tempfile.TemporaryDirectory(dir=work) as temp:
        entry=Path(temp)/'entry';handoff.render(json.dumps(req).encode(),entry,None)
        cfg=(entry/'grub.cfg').read_bytes().replace(b'console=tty0 ro\n',b'console=tty0 ro loglevel=3 systemd.mask=serial-getty@ttyS0.service\n')
        (work/'esp.raw').write_bytes(fat({'EFI/BOOT/BOOTX64.EFI':(LAB/'firmware/esp/EFI/BOOT/BOOTX64.EFI').read_bytes(),'EFI/BOOT/grub.cfg':cfg,'EFI/BOOT/grubenv':(entry/'armed.grubenv').read_bytes(),'EFI/CloudOS/grub.cfg':(PRODUCT/'esp/EFI/CloudOS/grub.cfg').read_bytes()}))
    extents=[(START,'head.raw',0),(ESP_SIZE//512,'esp.raw',0),(HOME_START-POOL_START,'../'+trial+'/disk.raw',POOL_START),(HOME_SIZE,'../installed-home/root.ext4',0),(2048,'tail.raw',0)]
    descriptor='# Disk DescriptorFile\nversion=1\nencoding="UTF-8"\nCID=434c5141\nparentCID=ffffffff\ncreateType="twoGbMaxExtentFlat"\n' + ''.join(f'RW {count} FLAT "{name}" {offset}\n' for count,name,offset in extents)+'ddb.adapterType = "lsilogic"\n'
    (work/'base.vmdk').write_text(descriptor,encoding='ascii')
    img=LAB.parents[0]/'layerboot-tools/qemu-2025/qemu-img.exe'
    subprocess.run([img,'create','-f','vmdk','-F','vmdk','-b','base.vmdk','target.vmdk'],cwd=work,check=True)
    info=json.loads(subprocess.check_output([img,'info','--output=json','target.vmdk'],cwd=work))
    if info['virtual-size']!=TOTAL*512 or info['backing-filename']!='base.vmdk':raise ValueError('unexpected QA child')
    (work/'linux-home.vmx').write_text(live_config(None,'CloudOS Linux installed return QA',True,'sata',guest_os='debian12-64')+'msg.autoAnswer = "TRUE"\n',encoding='utf-8')


if __name__=='__main__':
    parser=argparse.ArgumentParser(description=__doc__);parser.add_argument('trial');parser.add_argument('output');parser.add_argument('--select',choices=IDS,default='ubuntu');args=parser.parse_args()
    if not all(re.fullmatch('[A-Za-z0-9]+',name) for name in [args.trial,args.output]):parser.error('invalid QA directory name')
    create(args.trial,args.output,args.select)
