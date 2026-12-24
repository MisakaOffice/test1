"""Check isolated Windows boot evidence offline. Does not collect or authenticate observations.

One JSON object per trial. Use --gate G0 for a baseline only; G1 requires G0.
Do not omit unsuccessful attempts. No field is a path to be opened.

environment: isolated=true, deployment="independent-windows", mode="restore",
  hardware, firmware, software (shared version identifiers), initialFreeBytes,
  offlineBcdEvidenceId (reference to the offline BCD inspection).
targets: registered lowercase 32-hex instance ID -> expected systemMarker,
  activeId (qualified working disk identity), bcdSha256 and parentChainSha256
  (lowercase hex digests from offline inspection, including restore point).
original, efi: separate ordered arrays of all attempts, each with sampleId,
  entry (array name), round (1..N), instanceId, prepareMs, rebootMs, reclaimMs,
  peakBytes, dataMarker, returnedToCloudOS, result (success/failed/fallback),
  reason on failure, mandatory fallbackReason (null unless fallback), video and actual.
  Phase durations and byte counts must be positive. At least ten consecutive
  successes per path; every EFI click-to-logo must be <= 5000 ms.
  EFI must alternate two targets with transactionId and preparedInstanceIds=[instanceId].
  video: source="external-video", unique clipId, logoKind="windows" and
    powerMs, menuMs, clickMs, logoMs, desktopMs on that single clip's clock.
    Use the first recognizable Windows logo, not firmware/static/spinner.
    Use null for missing observations, never substitute a different event.
  actual: source="windows", sessionId, instanceId and the four target fields
    independently observed inside the booted system, not the requested values.
checks: each G1 fault case named below maps to {evidenceId, observed}.
All times are integer milliseconds. Evidence, sample, session, clip and
transaction IDs are unique across the trial. Summaries include all measured
attempts. rejected counts all invalid rounds, including failed and fallback
attempts. Exit 0: requested gate met, 1: unmet, 2: input error.
"""

import argparse
import json
from pathlib import Path
import re
from statistics import median
import sys


CHECKS = {'cancel': 'revoked', 'doubleClick': 'one-handoff',
          'loadFailure': 'consumed-returned', 'replay': 'rejected'}
IDENTITY = {'systemMarker', 'activeId', 'bcdSha256', 'parentChainSha256'}
ATTEMPT = {'sampleId', 'entry', 'round', 'instanceId', 'prepareMs', 'rebootMs', 'reclaimMs',
           'peakBytes', 'dataMarker', 'returnedToCloudOS', 'result', 'reason', 'fallbackReason',
           'video', 'actual'}


def summary(values):
    return {'median': median(values), 'worst': max(values)} if values else None


def text(value):
    return isinstance(value, str) and bool(value) and value == value.strip()


def unsigned(value):
    return type(value) is int and 0 <= value < 2**63


def record(value):
    return value if isinstance(value, dict) else {}


def unique(data, key, seen, issues):
    value = data.get(key)
    if not text(value) or value.casefold() in seen:
        issues.append(f'missing or reused {key}')
    else:
        seen.add(value.casefold())


def preflight(environment, targets, seen, errors):
    unique(environment, 'offlineBcdEvidenceId', seen, errors)
    extra = set(environment) - {'isolated', 'deployment', 'mode', 'hardware', 'firmware', 'software',
                                'initialFreeBytes', 'offlineBcdEvidenceId'}
    if extra:
        errors.append(f'unknown environment fields: {sorted(extra)}')
    if (environment.get('isolated') is not True or environment.get('deployment') != 'independent-windows' or
            environment.get('mode') != 'restore' or not unsigned(environment.get('initialFreeBytes')) or
            not environment['initialFreeBytes'] or
            not all(text(environment.get(key)) for key in ('hardware', 'firmware', 'software'))):
        errors.append('need isolated independent Windows restore environment, versions and initial free bytes')
    if not 1 <= len(targets) <= 2:
        errors.append('need one or two registered targets')
    identities = set()
    for identifier, value in targets.items():
        target = record(value)
        if not re.fullmatch('[0-9a-f]{32}', identifier) or identifier == '0' * 32 or set(target) != IDENTITY:
            errors.append(f'invalid registered target: {identifier}')
        for key in ('bcdSha256', 'parentChainSha256'):
            digest = target.get(key)
            if not text(digest) or not re.fullmatch('[0-9a-f]{64}', digest) or digest == '0' * 64:
                errors.append(f'{identifier}: invalid {key}')
        for key in ('systemMarker', 'activeId', 'bcdSha256'):
            unique(target, key, identities, errors)


def verify_boot(row, target, issues):
    actual = record(row.get('actual'))
    if not target:
        issues.append('unregistered instanceId')
    if actual.get('source') != 'windows' or set(actual) != IDENTITY | {'source', 'sessionId', 'instanceId'}:
        issues.append('need complete Windows source observations')
    for key, expected in {'instanceId': row.get('instanceId'), **target}.items():
        if actual.get(key) != expected:
            issues.append(f'actual {key} mismatch')


def measure(video, seen, times, issues):
    unique(video, 'clipId', seen, issues)
    stamps = ('powerMs', 'menuMs', 'clickMs', 'logoMs')
    if (set(video) != {'source', 'clipId', 'logoKind', 'desktopMs', *stamps} or
            video.get('source') != 'external-video' or video.get('logoKind') != 'windows' or
            not text(video.get('clipId')) or not all(unsigned(video.get(key)) for key in stamps)):
        issues.append(f"need external-video timestamps and Windows logo; got {video.get('source')!r}, "
                      f"logoKind={video.get('logoKind')!r}")
        return None
    power, menu, click, logo = (video[key] for key in stamps)
    desktop = video['desktopMs']
    if not power < menu <= click < logo or (desktop is not None and not (unsigned(desktop) and logo < desktop)):
        issues.append('invalid video timestamp order')
        return None
    times['powerToMenuMs'].append(menu - power)
    times['clickToLogoMs'].append(logo - click)
    if desktop is None:
        issues.append('desktop not observed')
    else:
        times['clickToDesktopMs'].append(desktop - click)
        times['powerToDesktopMs'].append(desktop - power)
    return logo - click


def path_report(entry, rows, targets, seen):
    errors = []
    if not isinstance(rows, list):
        errors.append(f'{entry}: expected an array')
        rows = []
    if len(rows) < 10:
        errors.append(f'{entry}: need at least 10 consecutive rounds')
    phases = ('prepareMs', 'rebootMs', 'reclaimMs')
    times = {key: [] for key in (*phases, 'powerToMenuMs', 'clickToLogoMs', 'clickToDesktopMs', 'powerToDesktopMs')}
    failures = fallbacks = successful = slow = 0
    previous = None
    allowed = ATTEMPT | ({'transactionId', 'preparedInstanceIds'} if entry == 'efi' else set())
    for number, item in enumerate(rows, 1):
        row = record(item)
        issues = []
        if set(row) - allowed:
            issues.append(f'unknown fields: {sorted(set(row) - allowed)}')
        unique(row, 'sampleId', seen, issues)
        unique(record(row.get('actual')), 'sessionId', seen, issues)
        identifier = row.get('instanceId')
        target = record(targets.get(identifier)) if text(identifier) else {}
        verify_boot(row, target, issues)
        if entry == 'efi':
            unique(row, 'transactionId', seen, issues)
            if row.get('preparedInstanceIds') != [identifier] or identifier == previous:
                issues.append('must alternate two instances, preparing only the selected one')
            previous = identifier
        if row.get('entry') != entry or not unsigned(row.get('round')) or row['round'] != number:
            issues.append(f'expected {entry} round {number}')
        if row.get('returnedToCloudOS') is not True or not text(row.get('dataMarker')):
            issues.append('missing return or data marker')
        result = row.get('result')
        if 'fallbackReason' not in row:
            issues.append('missing fallbackReason')
        if result == 'fallback' or row.get('fallbackReason') is not None or row.get('fallback'):
            fallbacks += 1
            issues.append(f"fallback: {row.get('fallbackReason') or 'unknown'}")
        if result not in ('success', 'fallback') or row.get('reason') is not None:
            failures += 1
            issues.append(f"{result}: {row.get('reason') or 'unknown'}")
        for key in phases:
            if unsigned(row.get(key)) and row[key] > 0:
                times[key].append(row[key])
            else:
                issues.append(f'invalid {key}')
        if not unsigned(row.get('peakBytes')) or not row['peakBytes']:
            issues.append('invalid peakBytes')
        elapsed = measure(record(row.get('video')), seen, times, issues)
        if entry == 'efi' and elapsed is not None and elapsed > 5000:
            slow += 1
            issues.append(f'{elapsed} ms exceeds 5000 ms')
        if issues:
            errors.append(f"{entry} round {number} ({row.get('sampleId')}): " + '; '.join(issues))
        else:
            successful += 1
    return {'attempts': len(rows), 'successful': successful, 'rejected': len(rows) - successful,
            'measured': len(times['clickToLogoMs']),
            'failures': failures, 'fallbacks': fallbacks, 'overBudget': slow, 'errors': errors,
            **{key: summary(values) for key, values in times.items()}}


def evaluate(document, gate='G1'):
    seen = set()
    errors = []
    targets = record(document.get('targets'))
    unknown = set(document) - {'environment', 'targets', 'original', 'efi', 'checks'}
    if unknown:
        errors.append(f'unknown fields: {sorted(unknown)}')
    preflight(record(document.get('environment')), targets, seen, errors)
    original = path_report('original', document.get('original'), targets, seen)
    baseline = not errors and not original['errors']
    report = {'G0': baseline, 'G1': None, 'original': original, 'errors': errors}
    if gate == 'G1' or 'efi' in document or 'checks' in document:
        report['efi'] = path_report('efi', document.get('efi'), targets, seen)
        if len(targets) != 2:
            errors.append('G1 requires two independent targets')
        checks = record(document.get('checks'))
        if set(checks) - CHECKS.keys():
            errors.append('unknown fault checks')
        for case, expected in CHECKS.items():
            check = record(checks.get(case))
            if set(check) != {'observed', 'evidenceId'} or check.get('observed') != expected:
                errors.append(f'{case}: need {expected}')
            unique(check, 'evidenceId', seen, errors)
        report['G1'] = baseline and not errors and not report['efi']['errors']
    return report


def distinct_fields(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise ValueError(f'duplicate field: {key!r}')
        result[key] = value
    return result


def invalid_constant(value):
    raise ValueError(f'invalid JSON number: {value}')


def main():
    parser = argparse.ArgumentParser(description=__doc__, epilog=f'Required checks: {CHECKS}',
                                     formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument('input', help='UTF-8 JSON file or - for stdin')
    parser.add_argument('--gate', choices=('G0', 'G1'), default='G1')
    args = parser.parse_args()
    try:
        raw = sys.stdin.buffer.read() if args.input == '-' else Path(args.input).read_bytes()
        document = json.loads(raw.decode('utf-8-sig'), object_pairs_hook=distinct_fields, parse_constant=invalid_constant)
        if not isinstance(document, dict):
            raise ValueError('expected a JSON object')
    except (OSError, ValueError, RecursionError) as error:
        parser.error(str(error))
    report = evaluate(document, args.gate)
    print(json.dumps(report, indent=2))
    return 0 if report[args.gate] else 1


if __name__ == '__main__':
    sys.exit(main())
