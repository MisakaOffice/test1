"""Offline published VHDX inventory and pipe reader for the LAN reuse audit."""

import argparse
import hashlib
import hmac
import json
import ntpath
import os
from pathlib import Path
import re
import struct
import subprocess
import sys
from contextlib import ExitStack, contextmanager
from unittest.mock import patch


ROOT = Path(__file__).resolve().parents[2]
sys.path[:0] = [str(ROOT / '.tmp/ltsc-fresh-1600/verify'), str(ROOT / '.tmp/gui-native-audit/vendor'), str(ROOT / '.tmp/d15-workstation/readers')]
import verify as reader
import checkpoints as points
from dissect.extfs import ExtFS
from dissect.hypervisor.disk import vmdk
from dissect.util.stream import RangeStream


BACKUPS = Path('E:/CloudOS-Logo-QA-20261204')
NATIVE_STATE = '/var/lib/cloudos-factory-native/'
LEGACY_DIRS = ('deploy-rc1-20261205', 'deploy-image-debug-01', 'deploy-image-debug-hivefix', 'deploy-image-two-slot-01')


def require(condition, message):
    if not condition:
        raise ValueError(message)


def offline(path):
    full = ntpath.normcase(str(path.parent))
    result = subprocess.run([str(reader.VMRUN), '-T', 'ws', 'list'], capture_output=True, check=True, timeout=12)
    lines = result.stdout.decode('mbcs').splitlines()
    header = re.fullmatch(r'Total running VMs:\s*(\d+)', lines[0]) if lines else None
    require(header and int(header[1]) == len(lines) - 1, 'cannot verify vmrun inventory')
    for line in lines[1:]:
        vmx = Path(line.strip().strip('"'))
        require(vmx.is_absolute() and vmx.suffix.lower() == '.vmx', 'unrecognized vmrun inventory entry')
        require(ntpath.normcase(str(vmx.parent)) != full, 'backup directory contains a running VM')
    require(not any(item.name.lower().endswith(('.lck', '.vmss', '.vmem')) for item in path.parent.iterdir()),
            'VM lock or suspended state in backup directory')


@contextmanager
def open_backup(name):
    require(name in LEGACY_DIRS, 'only independently named original-ltsc rollback backups are permitted')
    path = BACKUPS / name / 'original-ltsc.vmdk'
    receipt = json.loads((path.parent / 'installed.json').read_bytes())
    require(ntpath.normcase(receipt.get('backup', '')) == ntpath.normcase(str(path)), 'rollback receipt does not name this disk')
    offline(path)
    before = reader.safe_host_path(path)
    with patch.object(reader, 'DISK', path), reader.protected_image(path) as source:
        offline(path)
        header = reader.read_at(source, 0, 512)
        require(header[:4] == b'KDMV', 'not a monolithic sparse VMDK')
        capacity, _, offset, count = struct.unpack_from('<QQQQ', header, 12)
        require(capacity * 512 == 128 << 30 and 1 <= offset and 1 <= count <= 128 and
                (offset + count) * 512 <= before.st_size, 'unsupported VMDK extent/descriptor')
        descriptor = vmdk.DiskDescriptor.parse(reader.read_at(source, offset * 512, count * 512).split(b'\0', 1)[0].decode('ascii'))
        require(descriptor.attr.get('parentCID', '').lower() == 'ffffffff' and 'parentFileNameHint' not in descriptor.attr and
                descriptor.attr.get('createType') == 'monolithicSparse' and len(descriptor.extents) == 1 and
                descriptor.extents[0].type == 'SPARSE' and descriptor.extents[0].sectors == capacity and
                ntpath.basename(descriptor.extents[0].filename).lower() in ('ltsc.vmdk', path.name), 'external VMDK extent refused')
        source.seek(0)
        with patch.object(vmdk, 'open_parent', side_effect=ValueError('external VMDK parent refused')):
            disk = vmdk.VMDK(reader.ReadView(source))
        require(disk.size == capacity * 512 and len(disk.disks) == 1 and disk.disks[0].parent is None, 'unexpected resolved VMDK chain')
        yield path, disk
        offline(path)
        after = os.fstat(source.fileno())
        require((before.st_ino, before.st_size, before.st_mtime_ns) == (after.st_ino, after.st_size, after.st_mtime_ns), 'backup changed during read')


def read_state(system, path, limit):
    record = system.get(path)
    with record.open() as stream:
        data = stream.read(limit + 1)
    require(len(data) <= limit, f'oversized {path}')
    return data


def read_catalog(system):
    from dissect.extfs.exceptions import FileNotFoundError as ExtMissing

    try:
        raw = read_state(system, NATIVE_STATE + 'baseline-catalog.json', 2 << 20)
    except ExtMissing:
        return None
    key = read_state(system, NATIVE_STATE + 'baseline-catalog.key', 32)
    envelope = json.loads(raw)
    catalog = envelope['catalog']
    payload = re.fullmatch(rb'\{"catalog":(\{.*\}),"mac":"([0-9a-f]{64})"\}\n', raw)
    require(payload is not None and len(key) == 32 and any(key), 'uncanonical catalog envelope or missing local key')
    expected = hmac.new(key, f'cloudos/baseline-catalog/v{catalog["format"]}\0'.encode() + payload[1], hashlib.sha256).hexdigest()
    require(hmac.compare_digest(expected, payload[2].decode()), 'catalog HMAC does not verify')
    require(not catalog.get('pending'), 'pending catalog transaction')
    return catalog


def metadata(path, disk, handles):
    table = reader.gpt(disk, disk.size, 512, mirror=True)
    parts = table['partitions']
    require([part['number'] for part in parts] == [1, 2, 3, 4] and parts[3]['type'] == reader.BASIC, 'unexpected native GPT')
    fs = reader.partition_ntfs(disk, parts[3])
    flags = struct.unpack_from('<H', fs.mft.get(3).attributes.VOLUME_INFORMATION.data(), 10)[0]
    require(fs.volume_name == 'WINCACHE' and flags in (0, 0x80), 'WINCACHE is not offline-clean')
    require(reader.guest_record(fs, 'hiberfil.sys') is None, 'outer hibernation file present')
    system = ExtFS(RangeStream(disk, parts[2]['offset_bytes'], parts[2]['size_bytes']))
    catalog = read_catalog(system)
    boot = reader.guest_record(fs, reader.BOOT, directory=True)
    report = {'disk': str(path), 'gpt': table['disk_id'], 'p4': parts[3]['id'], 'ntfsFlags': flags,
              'bootFiles': sorted(boot.listdir(ignore_dos=True)), 'versions': [], 'published': None}
    if catalog is None:
        return report, None
    report.update({'catalogFormat': catalog['format'], 'catalogRevision': catalog['revision'],
                   'publishedGeneration': catalog.get('published'), 'release': catalog.get('release')})
    factory = json.loads(read_state(system, '/etc/tci/factory-native.json', 8192))
    report['systemId'], report['baseDigest'] = factory['systemId'], factory['baseSha256']
    base_record = points.require_record(fs, reader.BOOT + '\\base.vhdx')
    base, base_meta = handles.enter_context(points.open_vhdx(base_record, 'base.vhdx'))
    report['baseDataWriteGUID'] = base_meta['data_write_guid']
    parent = base
    chosen = None
    for item in catalog['versions']:
        local_id = item['id']
        if not local_id:
            continue
        filename = f'version-{local_id}.vhdx'
        record = points.require_record(fs, reader.BOOT + '\\' + filename)
        expected = item['image']
        identity = f'{record.segment:012x}:{record.header.SequenceNumber:04x}'
        require(expected['fileId'] == identity, 'published file does not match its catalog NTFS identity')
        node, info = handles.enter_context(points.open_vhdx(record, filename, parent if item.get('parent', 0) != 0 else base))
        child_digest = bytes(expected.get('contentDigest', [])).hex()
        info.update({'catalogDigest': child_digest or None, 'localGeneration': local_id})
        report['versions'].append(info)
        if catalog.get('published') == local_id or catalog['format'] == 1 and local_id == len(catalog['versions']) - 1:
            report['published'], chosen = info, record
        parent = node
    return report, chosen


@contextmanager
def open_sample(name):
    if name in LEGACY_DIRS:
        with open_backup(name) as opened:
            yield opened
        return
    from landist_rc_vmware import PARENT, guarded_parent
    from landist_windows_loopback import backing_chain, package_pin, paths, report_path, retained_guard, SOURCE
    from landist_rc_migrate import R1_RELEASE

    with ExitStack() as handles:
        if name == 'retained-r1':
            path = SOURCE / 'rc1-child.vmdk'
            stream, _ = handles.enter_context(retained_guard())
            expected = R1_RELEASE
        else:
            match = re.fullmatch('settle-([0-9a-f]{24})', name)
            require(match, 'expected a named backup, retained-r1 or settle-<published nonce>')
            nonce = match[1]
            folder, _ = paths(nonce, 'settle')
            path = folder / 'rc1-child.vmdk'
            report = json.loads(report_path(nonce, 'settle', '-publish').read_bytes())
            require(report['nonce'] == nonce and report['packageSha256'] == package_pin('settle')[1]
                    and report['protectedVMsPreserved'] and report['retainedR1Unchanged']
                    and report['outcome'] in ('r2-published', 'r3-published') and report['offlinePublished']['draft'] is False,
                    'no successful native source publish receipt')
            expected = report['offlinePublished']['releaseId']
            offline(path)
            handles.enter_context(guarded_parent())
            with patch.object(reader, 'DISK', path):
                stream = handles.enter_context(reader.protected_image(path))
            require(hashlib.file_digest(stream, 'sha256').hexdigest() == report['retainedFiles']['childSHA256'], 'published disk changed')
        backing_chain(path)
        parent = handles.enter_context(PARENT.open('rb'))
        ancestor = vmdk.VMDK(reader.ReadView(parent, str(PARENT)))

        def checked_parent(_, hint):
            require(Path(hint) == PARENT, 'unexpected parent hint in QA disk')
            return ancestor

        stream.seek(0)
        with patch.object(vmdk, 'open_parent', checked_parent):
            disk = vmdk.VMDK(reader.ReadView(stream, str(path)))
        parts = reader.gpt(disk, disk.size, 512, mirror=True)['partitions']
        system = ExtFS(RangeStream(disk, parts[2]['offset_bytes'], parts[2]['size_bytes']))
        catalog = read_catalog(system)
        require(catalog and not catalog.get('draft') and catalog['release']['records'][-1]['id'] == expected,
                'sample is not the receipt-bound published version')
        yield path, disk


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--backup', action='append', required=True)
    parser.add_argument('--stream', action='store_true', help='emit one or two catalog-selected VHDX streams after a JSON header line')
    parser.add_argument('--hash-published', action='store_true', help='verify the full digest of the catalog-selected file, without extracting it')
    args = parser.parse_args()
    require(len(set(args.backup)) == len(args.backup), 'duplicate backup')
    require(not args.stream or len(args.backup) <= 2, 'stream at most two named backups')
    require(not (args.stream and args.hash_published) and (not args.hash_published or len(args.backup) <= 2), 'hash at most two versions')
    with ExitStack() as handles:
        items = [metadata(*handles.enter_context(open_sample(name)), handles) for name in args.backup]
        rows = [report for report, _ in items]
        if not args.stream:
            if args.hash_published:
                for report, record in items:
                    if record is None:
                        continue
                    with record.open() as stream:
                        digest = hashlib.file_digest(stream, 'sha256').hexdigest()
                    require(digest == report['published']['catalogDigest'], 'published file SHA-256 differs from the authenticated catalog')
                    report['published']['observedDigest'] = digest
            print(json.dumps(rows, indent=2))
            return
        require(all(record is not None for _, record in items), 'one or more backups lack a catalog-selected published VHDX')
        if len(rows) == 2:
            require(rows[0]['baseDigest'] == rows[1]['baseDigest'] and rows[0]['baseDataWriteGUID'] == rows[1]['baseDataWriteGUID'],
                    'different V0: not suitable for this experiment')
        sys.stdout.buffer.write(json.dumps(rows, separators=(',', ':')).encode() + b'\n')
        for report, record in items:
            with record.open() as stream:
                remaining = record.size()
                while remaining:
                    block = stream.read(min(4 << 20, remaining))
                    require(bool(block), 'published VHDX ended early')
                    sys.stdout.buffer.write(block)
                    remaining -= len(block)
        sys.stdout.buffer.flush()


if __name__ == '__main__':
    main()
