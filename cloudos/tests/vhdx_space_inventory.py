"""Offline P4 WINCACHE VHDX space inventory (space-efficiency plan, stage 0).

Read-only: opens the target VMDK via dissect, lists CloudOS\\Boot files with their
logical sizes, VHDX BAT block-state histogram, and the NTFS allocation of the
Windows volume inside base.vhdx.
"""

import json
import struct
import sys
from pathlib import Path
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[2]
sys.path[:0] = [str(ROOT / '.tmp/ltsc-fresh-1600/verify'), str(ROOT / '.tmp/gui-native-audit/vendor')]
import verify as reader  # noqa: E402
from dissect.hypervisor.disk import vmdk  # noqa: E402
from dissect.ntfs import NTFS  # noqa: E402
from dissect.util.stream import RangeStream  # noqa: E402

STATES = {0: 'not_present', 1: 'undefined', 2: 'zero', 3: 'unmapped', 6: 'fully_present', 7: 'partially_present'}
BAT_GUID = '6677c22d23f600429d64115e9bfd4a08'
META_GUID = '06a27c8b90479a4bb8fe575f050f886e'
FILE_PARAMS = '3767a1ca36fa434db3b633f0aa44e76b'
VIRTUAL_SIZE = '2442a52f1bcd7648b2115dbed83bf4b8'
LOGICAL_SECTOR = '1dbf41816fa90947ba47f233a8faab5f'


def read_at(stream, offset, length):
    stream.seek(offset)
    data = stream.read(length)
    if len(data) != length:
        raise ValueError('short read')
    return data


def regions(stream):
    region = read_at(stream, 192 * 1024, 64 * 1024)
    count = struct.unpack_from('<I', region, 8)[0]
    found = {}
    for i in range(count):
        entry = region[16 + 32 * i: 16 + 32 * (i + 1)]
        found[entry[:16].hex()] = (struct.unpack_from('<Q', entry, 16)[0], struct.unpack_from('<I', entry, 24)[0])
    return found


def vhdx_summary(stream, size):
    out = {'fileSize': size}
    if read_at(stream, 0, 8) != b'vhdxfile':
        out['error'] = 'not vhdx'
        return out
    headers = [read_at(stream, 64 * 1024 * i, 4096) for i in (1, 2)]
    header = max(headers, key=lambda h: struct.unpack_from('<Q', h, 8)[0])
    out['logLength'] = struct.unpack_from('<I', header, 68)[0]
    found = regions(stream)
    bat, meta = found[BAT_GUID], found[META_GUID]
    table = read_at(stream, meta[0], 64 * 1024)
    entries = struct.unpack_from('<H', table, 10)[0]
    block = sector = virtual = None
    has_parent = leave = False
    for i in range(entries):
        item = table[32 + 32 * i: 32 + 32 * (i + 1)]
        guid, offset, length = item[:16].hex(), struct.unpack_from('<I', item, 16)[0], struct.unpack_from('<I', item, 20)[0]
        data = read_at(stream, meta[0] + offset, length)
        if guid == FILE_PARAMS:
            block = struct.unpack_from('<I', data, 0)[0]
            flags = struct.unpack_from('<I', data, 4)[0]
            leave, has_parent = bool(flags & 1), bool(flags & 2)
        elif guid == VIRTUAL_SIZE:
            virtual = struct.unpack_from('<Q', data, 0)[0]
        elif guid == LOGICAL_SECTOR:
            sector = struct.unpack_from('<I', data, 0)[0]
    out.update({'blockSize': block, 'virtualSize': virtual, 'hasParent': has_parent, 'leaveBlocksAllocated': leave})
    chunk_ratio = (1 << 23) * sector // block
    data_blocks = -(-virtual // block)
    total_entries = data_blocks + data_blocks // chunk_ratio + 1
    raw = read_at(stream, bat[0], min(bat[1], total_entries * 8))
    hist = {}
    payload = 0
    for index in range(data_blocks):
        pos = index + index // chunk_ratio
        state = struct.unpack_from('<Q', raw, pos * 8)[0] & 7
        key = STATES.get(state, str(state))
        hist[key] = hist.get(key, 0) + 1
        if state in (6, 7):
            payload += 1
    out['batHistogram'] = hist
    out['payloadBlocks'] = payload
    out['payloadBytes'] = payload * block
    out['firstBlockOffset'] = (struct.unpack_from('<Q', raw, 0)[0] >> 20) << 20
    return out


def ntfs_usage(stream, offset, size):
    fs = NTFS(RangeStream(stream, offset, size))
    data = fs.mft.get(6).open().read()
    used = sum(bin(b).count('1') for b in data)
    cluster = fs.cluster_size
    return {'clusterSize': cluster, 'totalClusters': fs.boot_sector.NumberSectors * fs.sector_size // cluster,
            'usedClusters': used, 'usedBytes': used * cluster}


def main():
    disk_path = Path(sys.argv[1]) if len(sys.argv) > 1 else Path('E:/CloudOS-Logo-QA-20261204/candidate/ltsc.vmdk')
    with disk_path.open('rb') as source:
        with patch.object(vmdk, 'open_parent', side_effect=ValueError('external parent refused')):
            disk = vmdk.VMDK(reader.ReadView(source))
        parts = reader.gpt(disk, disk.size, 512, mirror=True)['partitions']
        p4 = parts[3]
        fs = reader.partition_ntfs(disk, p4)
        p4fs = NTFS(RangeStream(disk, p4['offset_bytes'], p4['size_bytes']))
        bitmap = p4fs.mft.get(6).open().read()
        report = {'disk': str(disk_path), 'p4SizeBytes': p4['size_bytes'],
                  'p4UsedBytes': sum(bin(b).count('1') for b in bitmap) * p4fs.cluster_size, 'files': {}}
        boot = reader.guest_record(fs, reader.BOOT, directory=True)
        for name in sorted(boot.listdir(ignore_dos=True)):
            record = reader.guest_record(fs, reader.BOOT + '\\' + name)
            size = record.size()
            entry = {'size': size}
            if name.lower().endswith('.vhdx'):
                with record.open() as stream:
                    entry.update(vhdx_summary(stream, size))
                if not entry.get('hasParent') and entry.get('leaveBlocksAllocated'):
                    with record.open() as stream:
                        inner = RangeStream(stream, entry['firstBlockOffset'], entry['virtualSize'])
                        table = reader.gpt(inner, entry['virtualSize'], 512)
                        for part in table['partitions']:
                            if part['type'] == reader.BASIC:
                                entry['windowsVolume'] = ntfs_usage(inner, part['offset_bytes'], part['size_bytes'])
            report['files'][name] = entry
    print(json.dumps(report, indent=2, ensure_ascii=False, default=str))


if __name__ == '__main__':
    main()
