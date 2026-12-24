"""Check one isolated COM2 Enter -> Windows Logo trial, not Linux GUI clicks."""

import argparse
import hashlib
import json
from pathlib import Path
import re
import struct
import uuid

from factory_gui_boot import efi_boot_variables
from ready_logo import require, timestamp


def check_ticket(nvram, digest):
    name = 'CloudOSDirectLab\0'.encode('utf-16-le')
    vendor = uuid.UUID('62da17aa-7b10-4a1e-ae22-84369c10ac57').bytes_le
    header = vendor + struct.pack('<III', 7, len(name) + 33, len(name)) + name
    require(nvram.count(header) == 1 and header + b'\x02' + digest in nvram, 'missing consumed ticket')
    variables = efi_boot_variables(nvram)
    require('BootNext' not in variables and variables['BootOrder'] == bytes.fromhex('82a1050000000400'),
            'regular firmware order changed or pending request remains')


def measure_key(result, frames, folder, reviewed):
    key, logo = result['key'], result['logo']
    require(key and key['method'] == 'COM2 Enter' and logo and logo['score'] > .90, 'missing key or logo')
    require(not result.get('clipped') and not result['errors'] and len(frames) == result['frames'], 'capture failure')
    require(all(row['seq'] == index and (not index or row['ns'] > frames[index - 1]['ns'])
                for index, row in enumerate(frames)), 'bad frame clock')
    require(0 < logo['seq'] < len(frames) and all(logo[field] == frames[logo['seq']][field]
            for field in ('file', 'ns', 'stamp', 'utc')), 'incorrect logo frame')
    require(frames[0]['ns'] <= key['before'] < key['after'] < logo['ns'] and
            all(row['file'] != logo['file'] for row in frames[:logo['seq']]), 'wrong key chronology')
    require(all(re.fullmatch('[0-9a-f]{32}\\.png', row['file']) and (folder / row['file']).is_file()
                for row in frames), 'missing frame')
    require(hashlib.sha256((folder / logo['file']).read_bytes()).hexdigest() == reviewed, 'unreviewed logo')
    elapsed = (logo['ns'] - key['before']) / 1e6
    require(abs((logo['utc'] - key['utc']) / 1e6 - elapsed) < 100, 'host clock discontinuity')
    return elapsed


def audit(root, sample, reviewed):
    folder = root / sample
    result = json.loads((folder / 'result.json').read_bytes())
    frames = [json.loads(line) for line in (folder / 'frames.jsonl').read_bytes().splitlines()]
    elapsed = measure_key(result, frames, folder, reviewed)
    serial = (root / (sample + '-serial.txt')).read_text(errors='replace')
    digests = re.findall(r'DIRECT_LINUX BootNext=7E17 digest=([0-9a-f]{64})', serial)
    require(len(digests) == 1, 'missing single prepared transaction')
    check_ticket((root / (sample + '.nvram')).read_bytes(), bytes.fromhex(digests[0]))
    markers = ['DIRECT_START', 'SecureBoot=0 | BootCurrent=7E17', 'QA Bravo', 'DIRECT_READY',
               'DIRECT_ENTER', 'DIRECT_CONSUMED', 'phase=restore result=PASS', 'nativeVhd=true',
               'phase=restore shutdown=ACCEPTED exit=0']
    require('DIRECT_STOP' not in serial and all(serial.count(item) == 1 for item in markers)
            and all(serial.index(first) < serial.index(second) for first, second in zip(markers, markers[1:])),
            'invalid selector / native Windows trace')
    for stage in ['DIRECT_GPT_OK', 'DIRECT_NTFS_OK', 'DIRECT_VHDX_OK']:
        require(serial.count(stage) == 2 and serial.index(stage) < serial.index('DIRECT_READY')
                < serial.index('DIRECT_ENTER') < serial.rindex(stage) < serial.index('DIRECT_CONSUMED'), 'missing recheck')
    trace = (root / (sample + '-vmware.log')).read_text(errors='replace').splitlines()
    entries = [line for line in trace if 'About to do EFI boot:' in line]
    require(len(entries) == 2 and 'CloudOS GUI Native Desktop' in entries[0] and 'CloudOS EFI Direct Lab' in entries[1],
            'unexpected firmware boot path')
    firmware = timestamp(entries[1].split()[0])
    stops = [timestamp(line.split()[0]) for line in trace if 'guest has requested that the virtual machine be powered off' in line]
    require(len(stops) == 1 and firmware < result['key']['utc'] / 1e9 < result['logo']['utc'] / 1e9 < stops[0],
            'invalid firmware chronology')
    receipt = json.loads((root / (sample + '-restore.json')).read_bytes())
    require(receipt['ok'] and receipt['boot']['nativeVhd'] and receipt['explorer']['pid'] > 0 and not receipt['marker']['exists']
            and receipt['fixture']['exists'] and firmware < timestamp(receipt['timestampUtc']) < stops[0], 'stale receipt')
    disk = json.loads((root / (sample + '-audit.json')).read_bytes())
    before = json.loads((root / 'before-audit.json').read_bytes())
    require(disk['pool'] == before['pool'] and disk['factory'] == before['factory'] and
            disk['instances'].keys() == before['instances'].keys(), 'pool changed')
    for identity, row in disk['instances'].items():
        prior = before['instances'][identity]
        require(row['chain'][1:] == prior['chain'][1:] and row['bcd'] == prior['bcd'] and
                row['chain'][0]['mft_segment'] == prior['chain'][0]['mft_segment'], 'wrong chain')
        booted = any(event['eventId'] == 12 and firmware < timestamp(event['utc']) < stops[0] for event in row['events'])
        require(booted == (identity == '8d9a408d02d64193870f41d44512d583'), 'wrong instance booted')
        require(row['markers']['CloudOS-gui-1820-marker.txt'] is None, 'unexpected marker')
        if not booted:
            require(row['chain'][0]['bytes'] == prior['chain'][0]['bytes'], 'another disk changed size')
    return dict(sample=sample, enterToLogoMs=elapsed, passed=elapsed <= 5000, nativeVhd=True)


if __name__ == '__main__':
    parser = argparse.ArgumentParser()
    parser.add_argument('root', type=Path)
    parser.add_argument('sample')
    parser.add_argument('reviewed_logo_sha256')
    args = parser.parse_args()
    report = audit(args.root, args.sample, args.reviewed_logo_sha256)
    print(json.dumps(report))
    raise SystemExit(0 if report['passed'] else 1)
