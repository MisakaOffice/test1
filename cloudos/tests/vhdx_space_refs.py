"""Offline cross-check: which CloudOS\\Boot files are referenced by the P3 baseline catalog."""

import sys
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))
import landist_reuse_readonly as L  # noqa: E402
from dissect.hypervisor.disk import vmdk  # noqa: E402


def collect_ids(value, ids):
    if isinstance(value, dict):
        for key, item in value.items():
            if key == 'fileId' and isinstance(item, str):
                ids.add(item)
            collect_ids(item, ids)
    elif isinstance(value, list):
        for item in value:
            collect_ids(item, ids)


def main():
    path = Path(sys.argv[1]) if len(sys.argv) > 1 else Path('E:/CloudOS-Logo-QA-20261204/candidate/ltsc.vmdk')
    with path.open('rb') as source:
        with patch.object(vmdk, 'open_parent', side_effect=ValueError('external parent refused')):
            disk = vmdk.VMDK(L.reader.ReadView(source))
        parts = L.reader.gpt(disk, disk.size, 512, mirror=True)['partitions']
        system = L.ExtFS(L.RangeStream(disk, parts[2]['offset_bytes'], parts[2]['size_bytes']))
        catalog = L.read_catalog(system)
        ids = set()
        collect_ids(catalog, ids)
        if catalog.get('migratedActiveId'):
            ids.add(catalog['migratedActiveId'])
        p4 = L.reader.partition_ntfs(disk, parts[3])
        boot = L.reader.guest_record(p4, L.reader.BOOT, directory=True)
        orphan_bytes = 0
        for name in sorted(boot.listdir(ignore_dos=True)):
            record = L.reader.guest_record(p4, L.reader.BOOT + '\\' + name)
            identity = f'{record.segment:012x}:{record.header.SequenceNumber:04x}'
            status = 'REF' if identity in ids else 'ORPHAN'
            if status == 'ORPHAN':
                orphan_bytes += record.size()
            print(f'{name:55} {identity} {status:7} {record.size() >> 20:>7} MiB')
        print(f'orphan total {orphan_bytes >> 20} MiB')
        print('reclaimable ordinary', [item["txId"] for item in catalog.get('oldOrdinary', [])])
        print('retired drafts', [item["draft"]["id"] for item in catalog.get('retiredDrafts', [])])
        print('detached', [item['id'] for item in catalog.get('detached', [])])


if __name__ == '__main__':
    main()
