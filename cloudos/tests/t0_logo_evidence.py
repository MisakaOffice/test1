"""Offline T0 timing check. Input: one JSON file or - for stdin.

platform (hardware or vm), build, ledger (independent ordered sample IDs),
attempts (all 40 in ledger order). Retain failures, never substitute retries.
Each origin (factory/imported) x mode (restore/persist) occupies one contiguous
block of rounds 1..10. Each row repeats platform/build and supplies sampleId,
unique clipId, result=success, start=home-click (actual CloudOS home input),
logoKind=windows (reviewed first genuine Windows boot logo), t0LowerNs and
t3UpperNs on the same monotonic capture clock. See test_t0_logo_evidence.py.
References and reported observations are unverified, not proof of release.
Exit 0: hardware numbers qualify; 1: unmet, invalid or VM; 2: input error.
"""

import argparse
import json
from pathlib import Path
from statistics import median
import sys


def identifier(value):
    return isinstance(value, str) and bool(value) and value == value.strip()


def check(data):
    if not isinstance(data, dict):
        data = {}
    platform, build = data.get('platform'), data.get('build')
    report = dict(evidence='unverified', platform=platform, build=build, timingMet=False,
                  groups={}, errors=[])
    errors = report['errors']
    rows = data.get('attempts')
    if platform not in ('hardware', 'vm') or not identifier(build):
        errors.append('need one platform and fixed build')
    if not isinstance(rows, list) or len(rows) != 40 or not all(isinstance(row, dict) for row in rows):
        errors.append('need four blocks of ten attempts')
        return report
    if data.get('ledger') != [row.get('sampleId') for row in rows]:
        errors.append('attempts must match the complete ordered ledger')

    remaining = [(origin, mode) for origin in ('factory', 'imported') for mode in ('restore', 'persist')]
    seen = set()
    for offset in range(0, 40, 10):
        block = rows[offset:offset + 10]
        pair = block[0].get('origin'), block[0].get('mode')
        if pair not in remaining:
            errors.append(f'attempt {offset + 1}: unknown or repeated group')
            continue
        remaining.remove(pair)
        group = '-'.join(pair)
        times = []
        for number, row in enumerate(block, 1):
            label = f'{group} round {number}'
            for key in ('sampleId', 'clipId'):
                value = row.get(key)
                if not identifier(value) or value.casefold() in seen:
                    errors.append(f'{label}: missing or reused {key}')
                else:
                    seen.add(value.casefold())
            if ((row.get('origin'), row.get('mode')) != pair or type(row.get('round')) is not int
                    or row['round'] != number or row.get('platform') != platform or row.get('build') != build):
                errors.append(f'{label}: inconsistent group, sequence, platform or build')
            start, end = row.get('t0LowerNs'), row.get('t3UpperNs')
            if (row.get('result') != 'success' or row.get('start') != 'home-click'
                    or row.get('logoKind') != 'windows' or type(start) is not int or type(end) is not int
                    or not 0 <= start < end < 2**63):
                errors.append(f'{label}: missing or invalid home click to Windows logo evidence')
                continue
            elapsed = (end - start + 999999) // 1000000
            times.append(elapsed)
            if elapsed > 5000:
                errors.append(f'{label}: {elapsed} ms exceeds 5000 ms')
        report['groups'][group] = dict(count=len(block), measured=len(times),
                                       medianMs=median(times) if times else None, worstMs=max(times, default=None))
    report['timingMet'] = not errors
    return report


def unique_fields(pairs):
    fields = dict(pairs)
    if len(fields) != len(pairs):
        raise ValueError('duplicate JSON field')
    return fields


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument('file')
    source = parser.parse_args().file
    try:
        raw = sys.stdin.read() if source == '-' else Path(source).read_text(encoding='utf-8-sig')
        report = check(json.loads(raw, object_pairs_hook=unique_fields))
    except (OSError, ValueError) as error:
        print(json.dumps(dict(evidence='unverified', errors=[str(error)])))
        return 2
    print(json.dumps(report, indent=2))
    return 0 if report['platform'] == 'hardware' and report['timingMet'] else 1


if __name__ == '__main__':
    sys.exit(main())
