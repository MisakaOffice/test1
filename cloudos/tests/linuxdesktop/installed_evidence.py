"""Audit an offline installed-GUI trial through the operator-reviewed return frame."""

import argparse
import hashlib
import json
from pathlib import Path
import re

from grid_click import clean_return, verify_guest


def check_timeline(records, frame):
    clicks = resets = 0
    pressed = False
    final_id = None
    for record in records:
        command = record.get('execute')
        if command in ('system_reset', 'system_powerdown', 'quit', 'loadvm', 'human-monitor-command') or record.get('event') == 'SHUTDOWN':
            raise ValueError('not a continuous guest-initiated round trip')
        if record.get('event') == 'RESET':
            if record.get('data') != {'guest': True, 'reason': 'guest-reset'} or clicks < 3:
                raise ValueError('unexpected reset origin or premature reset')
            resets += 1
        if command == 'input-send-event' and not resets:
            for event in record['arguments']['events']:
                data = event['data']
                if event['type'] == 'btn' and data.get('button') == 'left':
                    if data['down'] == pressed:
                        raise ValueError('missing button transition')
                    pressed = data['down']
                    clicks += int(not pressed)
        if command == 'screendump' and re.split(r'[\\/]', record['arguments']['filename'])[-1] == frame:
            if resets != 2 or pressed or final_id is not None or record.get('id') is None:
                raise ValueError('return frame is not after exactly two guest resets')
            final_id = record['id']
        if final_id is not None and record.get('id') == final_id and record.get('return') == {}:
            return clicks, resets
    raise ValueError('missing successful return screenshot')


def audit(work, instance, host, slot, mode, distro, frame, expected_hash):
    if not re.fullmatch(r'frame-\d+\.png',frame):
        raise ValueError('expected a reviewed screenshot basename')
    data = (work/frame).read_bytes()
    if not data.startswith(b'\x89PNG\r\n\x1a\n') or hashlib.sha256(data).hexdigest() != expected_hash:
        raise ValueError('return image does not match the reviewed frame')
    serial = (work/'serial.log').read_text(errors='replace').replace('\r','')
    verify_guest(serial, instance, host, slot, mode, distro)
    if serial.count('GRAPHICAL_SESSION_OK') != 1:
        raise ValueError('expected exactly one graphical Linux session')
    prefix, suffix = serial.split('GRAPHICAL_SESSION_OK')
    option = re.compile(r'BdsDxe: starting (Boot[0-9A-Fa-f]{4} "CloudOS" from [^\n]+)')
    before, after = option.findall(prefix), option.findall(suffix)
    if len(before) != 2 or len(after) != 1 or len(set(before + after)) != 1:
        raise ValueError('expected the same registered CloudOS option on all three firmware boots')
    clean = suffix.find('CLOUDOS_SHUTDOWN_CLEAN reboot')
    if clean < 0 or clean >= option.search(suffix).start() or not clean_return(suffix, 1):
        raise ValueError('missing clean reboot before returning to firmware')
    with (work/'qmp.log').open('rb') as stream:
        clicks, resets = check_timeline((json.loads(line) for line in stream), frame)
    return {'distro':distro,'instance':instance,'host':host,'slot':slot,'mode':mode,'clicksBeforeBoot':clicks,
            'guestResets':resets,'returnFrame':frame,'reviewedSHA256':expected_hash}


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('work', type=Path)
    for field in ('instance','host','slot','mode','distro','frame','expected_hash'):
        parser.add_argument(field)
    print(json.dumps(audit(**vars(parser.parse_args())), indent=2))
