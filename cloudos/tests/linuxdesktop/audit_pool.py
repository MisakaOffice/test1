"""Offline, read-only end-of-run SHA-256 check against the population receipts."""

import argparse
import hashlib
import json
from pathlib import Path
import re

from dissect.extfs import ExtFS
from dissect.util.stream import RangeStream

from assemble import IDS, LAB, POOL_START


def receipts(logs):
    expected = {}
    for log in logs:
        text = log.read_text(errors='replace')
        if not re.search(r'^QA_POPULATED\s*$', text, re.M):
            raise ValueError(f'incomplete population: {log}')
        for path, size, digest in re.findall(r'^QA_POPULATED_FILE /pool/(\S+) (\d+) ([0-9a-f]{64})\s*$', text, re.M):
            if path in expected:
                raise ValueError('duplicate population receipt: '+path)
            expected[path] = int(size), digest
    return expected


def audit(work):
    expected = receipts(sorted(work.glob('populate*.log')))
    if (work/'refresh.log').is_file():
        for path,value in receipts([work/'refresh.log']).items():
            if not path.endswith('/initrd.next') or path[:-5] not in expected:raise ValueError('invalid QA refresh receipt')
            expected[path[:-5]]=value
    required = {f'cloudos-linux/{ident}/v0/{name}' for ident in IDS.values() for name in ('kernel','initrd','root.ext4')}
    if not required.issubset(expected):
        raise ValueError('missing initial digests for both desktop installations')
    if any(work.glob('*.lck')):
        raise ValueError('refuse to audit an active VMware disk')
    results = {}
    with (work/'disk.raw').open('rb') as source:
        pool = ExtFS(RangeStream(source, POOL_START*512, (work/'disk.raw').stat().st_size-POOL_START*512))
        if str(pool.uuid) != json.loads((work/'ids.json').read_bytes())['fs']:
            raise ValueError('wrong ext4 filesystem')
        for path in sorted(required):
            node = pool.get(path)
            with node.open() as content:
                digest = hashlib.sha256()
                while chunk := content.read(4 << 20):
                    digest.update(chunk)
            if (node.size,digest.hexdigest()) != expected[path]:
                raise ValueError('immutable layer changed: '+path)
            results[path] = digest.hexdigest()
    return results


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('trial');args=parser.parse_args()
    if not args.trial.isascii() or not args.trial.isalnum():parser.error('invalid trial')
    print(json.dumps(audit(LAB/args.trial), indent=2))
