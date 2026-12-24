"""Offline trial evidence. Run on Windows: python -B cloudos/tests/instance_trial_evidence.py --help"""

import argparse
from contextlib import ExitStack, contextmanager
import hashlib
import hmac
import json
import ntpath
import os
from pathlib import Path
import re
import struct
import subprocess
import tempfile
from unittest.mock import patch
import uuid
import xml.etree.ElementTree as ET

from landist_reuse_readonly import ExtFS, RangeStream, points, read_state, reader, require, vmdk
from dissect.hypervisor.disk import vhdx


REPO = Path(__file__).resolve().parents[2]
TRIAL = Path('E:/CloudOS-Multios-Trial-261208/trial.vmdk')
PARENT = Path('E:/CloudOS-Stage2-QA/ltsc.vmdk')
DISK_ID = '60184d56-1224-4004-8b00-182020261804'
CATALOG = '/var/lib/cloudos-imported-' + DISK_ID.upper()
SIGN = b'cloudos-systemcatalog-v1\0'
ID = re.compile('[a-f0-9]{32}')
DEFAULT_MARKER = r'Users\Public\stage2-qa-marker.txt'
EVENTS = {'Microsoft-Windows-Kernel-General': (12, 13), 'Microsoft-Windows-Kernel-Power': (41, 109),
          'EventLog': (6005, 6006, 6008), 'User32': (1074,)}


def no_locks(folder):
    require(not any(item.name.lower().endswith(('.lck', '.vmss', '.vmem')) for item in folder.iterdir()),
            f'VM lock or suspend state: {folder}')


def offline_listing(text):
    lines = text.strip().splitlines()
    require(lines and lines[0] == f'Total running VMs: {len(lines)-1}', 'unrecognized VMware inventory')
    denied = {ntpath.normcase(str(path.parent)) for path in (TRIAL, PARENT)}
    for line in lines[1:]:
        path = ntpath.normpath(line.strip().strip('"'))
        require(ntpath.isabs(path) and path.lower().endswith('.vmx') and ntpath.normcase(ntpath.dirname(path)) not in denied,
                'unrecognized or running trial/parent VM')


def guard():
    for path in (TRIAL, PARENT):
        reader.safe_host_path(path.parent)
        no_locks(path.parent)
    offline_listing(subprocess.check_output([reader.VMRUN, '-T', 'ws', 'list'], timeout=12).decode('mbcs'))


def embedded(stream, path):
    header = reader.read_at(stream, 0, 512)
    capacity, grain, offset, sectors = struct.unpack_from('<QQQQ', header, 12)
    require(header[:4] == b'KDMV' and not header[72] and capacity and 8 <= grain <= 8192 and
            0 < offset <= 128 and 0 < sectors <= 128, 'expected closed monolithic sparse VMDK: ' + str(path))
    text = reader.read_at(stream, offset*512, sectors*512).split(b'\0', 1)[0].decode('ascii')
    desc = vmdk.DiskDescriptor.parse(text)
    require(desc.attr.get('createType') == 'monolithicSparse' and len(desc.extents) == 1 and
            (desc.extents[0].type, desc.extents[0].sectors) == ('SPARSE', capacity) and
            desc.extents[0].filename.casefold() == path.name.casefold(), 'external or mismatched VMDK extent')
    stream.seek(0)
    return desc.attr, capacity


def open_chain(base, parent, overlay, child):
    root, capacity = embedded(base, parent)
    leaf, sectors = embedded(overlay, child)
    require(root.get('parentCID') == 'ffffffff' and 'parentFileNameHint' not in root and
            re.fullmatch('[a-fA-F0-9]{8}', root['CID']) and root['CID'] != 'ffffffff' and
            leaf.get('parentCID', '').lower() == root['CID'].lower() and sectors == capacity, 'VMDK parent CID/capacity mismatch')
    hint = leaf.get('parentFileNameHint', '')
    require(hint and ntpath.normcase(ntpath.normpath(ntpath.join(str(child.parent), hint))) ==
            ntpath.normcase(ntpath.normpath(str(parent))), 'VMDK parent is not the approved Stage2 disk')
    with patch.object(vmdk, 'open_parent', side_effect=ValueError('unexpected backing disk')):
        backing = vmdk.VMDK(reader.ReadView(base, str(parent)))
    with patch.object(vmdk, 'open_parent', return_value=backing):
        disk = vmdk.VMDK(reader.ReadView(overlay, str(child)))
    require(len(disk.disks) == 1 and disk.disks[0].parent is backing and disk.size == backing.size == capacity*512,
            'unbound COW reader')
    return disk


@contextmanager
def trial_disk():
    guard()
    with ExitStack() as stack:
        handles = []
        for path in (PARENT, TRIAL):
            with patch.object(reader, 'DISK', path):
                handles.append(stack.enter_context(reader.protected_image(path)))
        guard()
        before = [os.fstat(handle.fileno()) for handle in handles]
        yield open_chain(handles[0], PARENT, handles[1], TRIAL)
        guard()
        for old, handle in zip(before, handles):
            new = os.fstat(handle.fileno())
            require((old.st_ino, old.st_size, old.st_mtime_ns) == (new.st_ino, new.st_size, new.st_mtime_ns), 'disk changed')


def verify_catalog(raw, key):
    match = re.fullmatch(rb'\{"payload":(\{.*\}),"hmacSha256":"([a-f0-9]{64})"\}\s*', raw, re.S)
    require(match and len(key) == 32 and hmac.compare_digest(hmac.digest(key, SIGN + match[1], 'sha256').hex().encode(), match[2]),
            'invalid instance catalog HMAC')
    return json.loads(match[1])


def select_instance(state, requested):
    require(not state.get('pending') and ID.fullmatch(state['poolId']), 'pending or invalid instance pool')
    rows = state['instances']
    ids = [key for key, row in rows.items() if row['osType'] == 'windows' and (requested is None or key == requested)]
    require(len(ids) == 1 and ID.fullmatch(ids[0]) and rows[ids[0]]['instanceId'] == ids[0],
            'no unique registered Windows instance; specify --instance-id when needed')
    return rows[ids[0]]


class AlignedVHD(vhdx.VHDX):
    def read_sectors(self, sector, count):
        start = sector // 8 * 8
        end = (sector + count + 7) // 8 * 8
        require(0 <= start <= end and end*self.sector_size <= self.size, 'out-of-range VHDX read')
        blocks = []
        while start < end:
            span = min(end-start, self._sectors_per_block-start%self._sectors_per_block)
            data = super().read_sectors(start, span)
            require(len(data) == span*self.sector_size, 'short VHDX read')
            blocks.append(data)
            start += span
        offset = sector % 8 * self.sector_size
        return b''.join(blocks)[offset:offset+count*self.sector_size]


def event_summary(data):
    namespace = '{http://schemas.microsoft.com/win/2004/08/events/event}'
    root = ET.fromstring(data)
    require(root.tag == 'Events' or root.tag == namespace+'Events', 'invalid event XML root')
    result = []
    for event in root:
        system = event.find(namespace+'System')
        provider = system.find(namespace+'Provider').attrib['Name']
        number = int(system.findtext(namespace+'EventID'))
        require(number in EVENTS.get(provider, ()) and system.findtext(namespace+'Channel') == 'System', 'unexpected event')
        result.append({'provider': provider, 'eventId': number, 'recordId': int(system.findtext(namespace+'EventRecordID')),
                       'utc': system.find(namespace+'TimeCreated').attrib['SystemTime']})
    return result


def observe_windows(fs, markers, scratch, role):
    evidence = {}
    for path in markers:
        require(len(path) <= 240 and all(re.fullmatch(r'[\w .-]+', part) and part not in ('.','..')
                for part in path.split('\\')), 'expected guest-relative marker path')
        record = reader.guest_record(fs, path)
        raw = reader.guest_bytes(record, 65536) if record else None
        evidence[path] = None if raw is None else {'sha256': hashlib.sha256(raw).hexdigest(), 'bytes': len(raw),
                                                   'text': raw[:1024].decode('utf-8-sig', 'replace')}
    record = reader.guest_record(fs, r'Windows\System32\winevt\Logs\System.evtx')
    require(record is not None, 'Windows System.evtx missing')
    data = reader.guest_bytes(record, 256 << 20)
    require(data.startswith(b'ElfFile\0'), 'invalid EVTX magic')
    copy = scratch / (role+'-System.evtx')
    with copy.open('xb') as output:
        output.write(data)
    filters = ['(Provider[@Name="'+name+'"] and ('+' or '.join(f'EventID={number}' for number in ids)+'))' for name, ids in EVENTS.items()]
    command = [Path(os.environ['SystemRoot'])/'System32/wevtutil.exe', 'qe', copy, '/lf:true', '/rd:true', '/uni:true',
               '/c:40', '/f:xml', '/e:Events', '/q:*[System['+' or '.join(filters)+']]']
    xml = subprocess.check_output(command, timeout=60)
    return {'markers': evidence, 'systemEvtxSHA256': hashlib.sha256(data).hexdigest(), 'events': event_summary(xml)}


def measure(ntfs, folder, allowed, markers, scratch, role):
    chain = []
    with ExitStack() as stack:
        def layer(name):
            require(name in allowed and name not in [row['name'] for row in chain] and len(chain) < 32, 'invalid VHDX parent chain')
            rec = reader.guest_record(ntfs, folder+'\\'+name)
            require(rec is not None, 'missing '+folder+'\\'+name)
            stream = stack.enter_context(rec.open())
            with patch.object(points, 'INNER_SIZE', 128 << 30):
                header, _ = points.vhdx_metadata(stream, rec.size())
            info = {'name': name, **points.record_id(rec), 'fileWriteId': str(uuid.UUID(bytes_le=header[16:32])),
                    'dataWriteId': str(uuid.UUID(bytes_le=header[32:48]))}
            chain.append(info)
            if name == 'active.vhdx':
                stream.seek(0)
                digest = hashlib.sha256()
                total = 0
                while block := stream.read(4 << 20):
                    digest.update(block)
                    total += len(block)
                require(total == rec.size(), 'short active file hash')
                info['sha256'] = digest.hexdigest()
            def sibling(_, locator):
                relative = locator['relative_path'].removeprefix('.\\')
                require(re.fullmatch(r'base\.vhdx|version-\d+\.vhdx', relative), 'non-sibling VHDX parent')
                parent = layer(relative)
                require(uuid.UUID(locator['parent_linkage']) == uuid.UUID(bytes_le=parent.header.data_write_guid), 'wrong VHDX parent write ID')
                info['parent'] = relative
                return parent
            stream.seek(0)
            with patch.object(vhdx, 'open_parent', sibling):
                image = AlignedVHD(reader.ReadView(stream, name))
            require(image.header.dumps()[:80] == header[:80] and image.has_parent == (name != 'base.vhdx'), 'unexpected VHDX header/parent')
            info['virtualDiskId'] = str(image.id)
            return image
        image = layer('active.vhdx')
        parts = reader.gpt(image, image.size, image.sector_size, mirror=True)['partitions']
        systems = []
        for part in parts:
            if part['type'] != reader.BASIC or reader.read_at(image, part['offset_bytes']+3, 8) != b'NTFS    ':
                continue
            fs = reader.partition_ntfs(image, part)
            if reader.guest_record(fs, r'Windows\System32\ntoskrnl.exe') is not None:
                systems.append((part, fs))
        require(len(systems) == 1, 'no unique Windows NTFS system partition')
        part, fs = systems[0]
        return {'folder': folder, 'chain': chain, 'windowsPartitionId': part['id'], **observe_windows(fs, markers, scratch, role)}


def registered_instance(system, requested):
    path = CATALOG+'/catalog.json'
    raw = read_state(system, path, 64<<20)
    require(not raw.startswith(b'regf'),
            f'P3 catalog preflight: {path} is a REGF hive, not a signed instance catalog '
            f'({len(raw)} bytes, SHA-256 {hashlib.sha256(raw).hexdigest()}); no active VHDX measured')
    key = read_state(system, CATALOG+'/catalog.key', 32)
    state = verify_catalog(raw, key)
    row = select_instance(state, requested)
    assets = {item['role']: item['name'] for item in row['artifacts'] if item['role'] in ('active', 'v0', 'v1')}
    require(assets.get('active') == 'active.vhdx' and assets.get('v0') == 'base.vhdx' and
            assets.get('v1', 'version-1.vhdx') == 'version-1.vhdx', 'missing or unexpected instance boot assets')
    return state['poolId'], row, set(assets.values()), key


def collect(disk, requested, markers, scratch, factory_only):
    gpt = reader.gpt(disk, disk.size, 512, mirror=True)
    require(gpt['disk_id'] == DISK_ID and [p['number'] for p in gpt['partitions']] == [1,2,3,4], 'wrong trial GPT')
    linux, cache = gpt['partitions'][2:]
    if not factory_only:
        system = ExtFS(RangeStream(disk, linux['offset_bytes'], linux['size_bytes']))
        pool, row, allowed, key = registered_instance(system, requested)
    ntfs = reader.partition_ntfs(disk, cache)
    require(ntfs.volume_name == 'WINCACHE', 'wrong cache')
    if not factory_only:
        root = 'CloudOS-Instances\\'+pool
        seal = reader.guest_bytes(reader.guest_record(ntfs, root+'\\.pool-binding'), 32)
        require(hmac.compare_digest(seal, hmac.digest(key, SIGN+b'image-pool\0'+pool.encode(), 'sha256')), 'pool binding mismatch')
    boot = reader.guest_record(ntfs, reader.BOOT, directory=True)
    result = {'trial': str(TRIAL), 'parent': str(PARENT), 'diskId': DISK_ID,
              'factory': measure(ntfs, reader.BOOT, set(boot.listdir(ignore_dos=True)), markers, scratch, 'factory')}
    if factory_only:
        return result
    instance = row['instanceId']
    result.update(poolId=pool, instanceId=instance, instanceName=row['name'],
                  instance=measure(ntfs, root+'\\instances\\'+instance, allowed, markers, scratch, 'instance'))
    factory, imported = (result[role]['chain'][0] for role in ('factory', 'instance'))
    require(factory['mft_segment'] != imported['mft_segment'], 'active files alias the same NTFS record')
    return result


def main():
    parser = argparse.ArgumentParser(description='Read the fixed offline trial/Stage2 chain. JSON on stdout only after final guard.')
    group = parser.add_mutually_exclusive_group()
    group.add_argument('--instance-id', help='registered 32-hex ID (default: exactly one Windows instance)')
    group.add_argument('--factory-only', action='store_true', help='take a factory baseline before import')
    parser.add_argument('--marker', action='append', help=r'guest-relative path, repeatable; default Users\Public\stage2-qa-marker.txt')
    args = parser.parse_args()
    with trial_disk() as disk, tempfile.TemporaryDirectory(prefix='trial-evtx-') as scratch:
        result = collect(disk, args.instance_id, args.marker or [DEFAULT_MARKER], Path(scratch), args.factory_only)
    print(json.dumps(result, ensure_ascii=True, indent=2))


if __name__ == '__main__':
    main()
