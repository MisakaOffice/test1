"""Audit prepared Linux GUI -> BootNext measurements, not EFI G0/G1 certification."""

import argparse
from datetime import datetime
import hashlib
import json
from pathlib import Path
import re
from statistics import median


def require(condition, message):
    if not condition:
        raise ValueError(message)


def measure(result, frames):
    click, logo = result['click'], result['logo']
    require(not result.get('clipped') and not result['errors'] and not click['error'], 'capture error')
    require(logo and logo.get('score', 0) > .90 and len(frames) == result['frames'], 'missing logo or frames')
    require(all(row['seq'] == index and (not index or row['ns'] > frames[index - 1]['ns'])
                for index, row in enumerate(frames)), 'broken frame clock')
    require(0 < logo['seq'] < len(frames) and all(logo[key] == frames[logo['seq']][key]
            for key in ('file', 'ns')), 'wrong first frame')
    require(frames[0]['ns'] <= click['before'] < click['after'] < logo['ns'], 'wrong click clock')
    require(all(row['file'] != logo['file'] for row in frames[:logo['seq']]), 'logo already present')
    return (logo['ns'] - click['before']) / 1_000_000


def timestamp(value):
    return datetime.fromisoformat(value.replace('Z', '+00:00')).timestamp()


def audit(root, sample, references):
    folder = root / sample
    result = json.loads((folder / 'result.json').read_text())
    frames = [json.loads(line) for line in (folder / 'frames.jsonl').read_text().splitlines()]
    elapsed = measure(result, frames)
    logo = result['logo']
    names = {row['file'] for row in frames}
    require(all(re.fullmatch(r'[a-f0-9]{32}\.png', name) and (folder / name).is_file()
                for name in names), 'missing frame')
    require(all(logo[key] == frames[logo['seq']][key] for key in ('utc', 'stamp')), 'wrong frame timestamp')
    require(abs((logo['utc'] - result['click']['utc']) / 1e6 - elapsed) < 100, 'host clock discontinuity')
    image = (folder / logo['file']).read_bytes()
    require(hashlib.sha256(image).hexdigest() in references, 'frame differs from visually reviewed Logo')
    click = json.loads(result['click']['reply'])
    require(click['event'] == 'x11-pointer' and click['wmclass'] == 'cloudos/cloudos'
            and click['label'] == sample + '-click', 'wrong UI action')
    serial = (root / (sample + '-serial.txt')).read_text(encoding='utf8')
    ready = re.findall(r'restore-ready id=([a-f0-9]{32}) prepare=(\d+)ms', serial)
    armed = re.findall(r'restore-armed id=([a-f0-9]{32}) submit=(\d+)ms', serial)
    require(len(ready) == len(armed) == 1 and ready[0][0] == armed[0][0], 'missing single handoff')
    identity = ready[0][0]
    trace = (root / (sample + '-vmware.log')).read_text(errors='replace').splitlines()

    def event(needle):
        events = [timestamp(line.split()[0]) for line in trace if needle in line]
        require(len(events) == 1, 'expected one ' + needle)
        return events[0]

    reset = event('guest has requested that the virtual machine be hard reset')
    firmware = event('About to do EFI boot: CloudOS Windows Instance')
    poweroff = event('guest has requested that the virtual machine be powered off')
    require(event('About to do EFI boot: CloudOS GUI Native Desktop') < timestamp(click['sentAtUtc'])
            < reset < firmware < logo['utc'] / 1e9 < poweroff, 'wrong firmware chronology')
    phase = re.findall(r'phase=(seed|restore) result=PASS .*nativeVhd=true', serial)
    require(len(phase) == 1 and 'shutdown=ACCEPTED exit=0' in serial, 'no native login or shutdown')
    receipt = json.loads((root / (sample + '-' + phase[0] + '.json')).read_text())
    require(receipt['ok'] and receipt['boot']['nativeVhd'] and receipt['explorer']['pid'] > 0
            and firmware < timestamp(receipt['timestampUtc']) < poweroff, 'stale Windows receipt')
    disk = json.loads((root / (sample + '-audit.json')).read_text())
    baseline = json.loads((root / 'before-audit.json').read_text())
    require(disk['factory'] == baseline['factory'] and disk['pool'] == baseline['pool']
            and disk['instances'].keys() == baseline['instances'].keys(), 'installation changed')
    for key, row in disk['instances'].items():
        original = baseline['instances'][key]
        require(row['chain'][1:] == original['chain'][1:] and row['bcd'] == original['bcd']
                and row['chain'][0]['mft_segment'] == original['chain'][0]['mft_segment'], 'wrong disk chain')
        marker = row['markers']['CloudOS-gui-1820-marker.txt'] is not None
        require(marker == (key == identity and phase[0] == 'seed'), 'marker mismatch')
        if key != identity:
            require(row['chain'][0]['bytes'] == original['chain'][0]['bytes'], 'another disk is active')
    target = disk['instances'][identity]
    require(receipt['marker']['exists'] == (phase[0] == 'seed') and any(
        item['eventId'] == 12 and firmware < timestamp(item['utc']) < poweroff for item in target['events']),
        'missing matching Windows boot event')
    return dict(sample=sample, target=target['name'], phase=phase[0], prepareMs=int(ready[0][1]),
                submitMs=int(armed[0][1]), firmwareMs=round((firmware-reset)*1000),
                clickNs=result['click']['before'], clickToLogoMs=elapsed, passed=elapsed <= 5000)


def summarize(rows):
    require(rows and all(row['clickNs'] > rows[index-1]['clickNs'] for index, row in enumerate(rows) if index),
            'replayed or out-of-order capture')
    times = [row['clickToLogoMs'] for row in rows]
    targets = {row['target'] for row in rows}
    alternating = len(targets) == 2 and all(first['target'] != second['target']
                                           for first, second in zip(rows, rows[1:]))
    restored = all(any(sample['target'] == target and sample['phase'] == 'seed' and
                       any(later['target'] == target and later['phase'] == 'restore' for later in rows[index+1:])
                       for index, sample in enumerate(rows)) for target in targets)
    return dict(samples=len(rows), medianMs=median(times), maxMs=max(times),
                allWithin5s=max(times) <= 5000, alternating=alternating, restored=restored,
                preparedGuiTenPass=len(rows) >= 10 and alternating and restored and max(times) <= 5000)


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('root', type=Path)
    parser.add_argument('reference', help='SHA-256 of the manually reviewed Windows logo PNG')
    parser.add_argument('--also-reviewed', action='append', default=[], help='additional reviewed PNG SHA-256')
    parser.add_argument('samples', nargs='+')
    parser.add_argument('--ten', action='store_true', help='require ten alternating prepared GUI boots and both marker cycles')
    args = parser.parse_args()
    require(len(set(args.samples)) == len(args.samples), 'duplicate trial')
    references = {args.reference, *args.also_reviewed}
    require(all(re.fullmatch('[a-f0-9]{64}', digest) for digest in references), 'invalid reference')
    rows = [audit(args.root, sample, references) for sample in args.samples]
    summary = summarize(rows)
    print(json.dumps(dict(trials=rows, summary=summary), indent=2))
    raise SystemExit(0 if summary['preparedGuiTenPass' if args.ten else 'allWithin5s'] else 1)
