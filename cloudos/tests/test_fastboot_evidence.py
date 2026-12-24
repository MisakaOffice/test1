"""Synthetic inputs for the offline validator only, not boot evidence."""

import json
from pathlib import Path
import subprocess
import sys
import unittest

import fastboot_evidence as evidence


CLI = Path(__file__).with_name('fastboot_evidence.py')


def trial(rounds=10):
    targets = {letter * 32: {'systemMarker': 'marker-' + letter, 'activeId': 'disk-' + letter,
                             'bcdSha256': letter * 64, 'parentChainSha256': 'c' * 64}
               for letter in 'ab'}

    def sample(entry, number):
        name = f'{entry}-{number}'
        target = list(targets)[(number - 1) % 2]
        delay = 8500 if entry == 'original' else 4000 + number * 100
        row = {'sampleId': name, 'entry': entry, 'round': number, 'instanceId': target,
               'result': 'success', 'fallbackReason': None, 'returnedToCloudOS': True,
               'prepareMs': 600, 'rebootMs': 5000,
               'reclaimMs': 800, 'peakBytes': 123456, 'dataMarker': 'data-' + name,
               'video': {'source': 'external-video', 'clipId': 'clip-' + name, 'powerMs': 0,
                         'menuMs': 7000, 'clickMs': 8000, 'logoKind': 'windows',
                         'logoMs': 8000 + delay, 'desktopMs': 23000},
               'actual': {'source': 'windows', 'sessionId': 'session-' + name,
                          'instanceId': target, **targets[target]}}
        if entry == 'efi':
            row.update(transactionId='tx-' + name, preparedInstanceIds=[target])
        return row

    return {'environment': {'isolated': True, 'deployment': 'independent-windows', 'mode': 'restore',
                            'hardware': 'test-host', 'firmware': 'test-version', 'software': 'test-build',
                            'initialFreeBytes': 1000000, 'offlineBcdEvidenceId': 'offline-bcd'},
            'targets': targets,
            'original': [sample('original', number) for number in range(1, rounds + 1)],
            'efi': [sample('efi', number) for number in range(1, rounds + 1)],
            'checks': {case: {'evidenceId': 'check-' + case, 'observed': outcome}
                       for case, outcome in [('cancel', 'revoked'), ('doubleClick', 'one-handoff'),
                                             ('loadFailure', 'consumed-returned'), ('replay', 'rejected')]}}


class FastbootEvidenceTest(unittest.TestCase):
    def run_cli(self, document, *options, status=0):
        result = subprocess.run([sys.executable, '-B', str(CLI), *options, '-'],
                                input=json.dumps(document), capture_output=True, text=True)
        self.assertEqual(result.returncode, status, result.stderr or result.stdout)
        return json.loads(result.stdout)

    def test_separate_baseline_and_efi_at_inclusive_limit(self):
        report = self.run_cli(trial())
        self.assertTrue(report['G0'] and report['G1'])
        self.assertEqual(report['original']['clickToLogoMs'], {'median': 8500, 'worst': 8500})
        self.assertEqual(report['efi']['clickToLogoMs'], {'median': 4550, 'worst': 5000})
        self.assertEqual(report['efi']['powerToMenuMs']['median'], 7000)
        self.assertEqual(report['efi']['clickToDesktopMs']['worst'], 15000)

    def test_baseline_alone_requires_explicit_g0(self):
        document = trial()
        del document['efi'], document['checks']
        report = self.run_cli(document, '--gate', 'G0')
        self.assertTrue(report['G0'])
        self.assertIsNone(report['G1'])
        self.assertFalse(self.run_cli(document, status=1)['G1'])

    def test_no_pooling_gaps_reordering_or_relabelling(self):
        for entry in ('original', 'efi'):
            for change in ('short', 'gap', 'reordered', 'other-entry', 'boolean'):
                with self.subTest(entry=entry, change=change):
                    document = trial()
                    rows = document[entry]
                    if change == 'short':
                        rows.pop()
                    elif change == 'gap':
                        rows[-1]['round'] = 11
                    elif change == 'reordered':
                        rows.reverse()
                    elif change == 'other-entry':
                        rows[0]['entry'] = 'original' if entry == 'efi' else 'efi'
                    else:
                        rows[0]['round'] = True
                    report = evidence.evaluate(document)
                    self.assertFalse(report['G1'])
                    self.assertEqual(report['G0'], entry == 'efi')
                    self.assertTrue(report[entry]['errors'])

    def test_slow_eleventh_round_is_not_trimmed(self):
        document = trial(11)
        document['efi'][-1]['video']['logoMs'] = 13001
        report = self.run_cli(document, status=1)
        self.assertTrue(report['G0'])
        self.assertEqual(report['efi']['clickToLogoMs']['worst'], 5001)
        self.assertEqual(report['efi']['overBudget'], 1)
        self.assertIn('efi-11', str(report['efi']['errors']))

    def test_non_windows_frames_or_bad_timebase_are_not_measurements(self):
        for field, value in [('source', 'efi'), ('source', 'stopwatch'), ('clipId', ' '),
                             ('logoKind', 'firmware'), ('logoKind', 'spinner'), ('logoKind', 'desktop'),
                             ('logoKind', 'static'), ('logoKind', None), ('logoMs', 8000),
                             ('powerMs', -1), ('menuMs', 9000), ('clickMs', True), ('logoMs', 9000.5),
                             ('logoMs', None), ('desktopMs', 12000), ('logoClock', 'another-video')]:
            with self.subTest(field=field, value=value):
                document = trial()
                document['efi'][0]['video'][field] = value
                report = evidence.evaluate(document)
                self.assertFalse(report['G1'])
                self.assertEqual(report['efi']['measured'], 9)

    def test_phase_times_and_user_wait_remain_separate(self):
        report = evidence.evaluate(trial())['efi']
        for key, worst in [('prepareMs', 600), ('reclaimMs', 800), ('rebootMs', 5000),
                           ('powerToDesktopMs', 23000)]:
            self.assertEqual(report[key]['worst'], worst)
        for field in ('prepareMs', 'reclaimMs', 'rebootMs', 'peakBytes'):
            for value in (None, -1, '12', False):
                with self.subTest(field=field, value=value):
                    document = trial()
                    document['original'][0][field] = value
                    self.assertFalse(evidence.evaluate(document)['G0'])

    def test_failures_and_fallbacks_remain_visible_even_with_ten_later_successes(self):
        document = trial(12)
        for row in document['efi']:
            row['video']['logoMs'] = 12000
        document['efi'][0].update(result='failed', reason='timeout', video=None, actual=None)
        document['efi'][1].update(result='fallback', fallbackReason='UNCLEAN')
        report = self.run_cli(document, status=1)
        path = report['efi']
        self.assertFalse(report['G1'])
        self.assertEqual((path['attempts'], path['failures'], path['fallbacks']), (12, 1, 1))
        self.assertEqual((path['measured'], path['successful']), (11, 10))
        self.assertIn('timeout', str(path['errors']))
        self.assertIn('UNCLEAN', str(path['errors']))

    def test_contradictory_or_skipped_success_is_not_accepted(self):
        for change in ({'fallbackReason': 'HOLD'}, {'result': 'skipped'}, {'fallback': True},
                       {'returnedToCloudOS': 1}, {'reason': 'failed'}, {'dataMarker': ''}):
            with self.subTest(change=change):
                document = trial()
                document['original'][2].update(change)
                report = evidence.evaluate(document)
                self.assertFalse(report['G0'] or report['G1'])
                self.assertIn('original-3', str(report['original']['errors']))

    def test_no_implicit_no_fallback_or_zero_phase_placeholders(self):
        for field in ('fallbackReason', 'prepareMs', 'rebootMs', 'reclaimMs'):
            with self.subTest(field=field):
                document = trial()
                row = document['efi'][0]
                if field == 'fallbackReason':
                    del row[field]
                else:
                    row[field] = 0
                report = evidence.evaluate(document)
                self.assertFalse(report['G1'])
                self.assertIn(field, str(report['efi']['errors']))

    def test_firmware_only_is_identifiable_as_unmeasured_in_report(self):
        document = trial()
        document['efi'][0]['video']['logoKind'] = 'firmware'
        report = evidence.evaluate(document)['efi']
        self.assertIn('firmware', str(report['errors']))
        self.assertEqual(report['rejected'], 1)
        self.assertEqual(report['measured'], 9)

    def test_reused_or_empty_ids_are_not_independent_observations(self):
        for section, key in [(None, 'sampleId'), ('video', 'clipId'), ('actual', 'sessionId'),
                             (None, 'transactionId')]:
            for source in ('original', 'efi', None):
                if source == 'original' and key == 'transactionId':
                    continue
                with self.subTest(section=section, key=key, source=source):
                    document = trial()
                    dest = document['efi'][2]
                    origin = document[source or 'efi'][0]
                    if section:
                        dest, origin = dest[section], origin[section]
                    dest[key] = origin[key] if source else ' '
                    report = evidence.evaluate(document)
                    self.assertFalse(report['G1'])
                    self.assertIn(key, str(report['efi']['errors']))

    def test_requires_isolated_registered_windows_and_common_baseline(self):
        for key, value in [('isolated', 1), ('deployment', 'factory'), ('mode', 'persistent'),
                           ('firmware', ''), ('hardware', None), ('software', ' '),
                           ('initialFreeBytes', 0), ('offlineBcdEvidenceId', None)]:
            with self.subTest(key=key):
                document = trial()
                document['environment'][key] = value
                report = evidence.evaluate(document)
                self.assertFalse(report['G0'] or report['G1'])
        document = trial()
        document['efi'][0]['environment'] = {'hardware': 'other'}
        self.assertFalse(evidence.evaluate(document)['G1'])
        document = trial()
        document['environment']['source'] = 'ovmf-probe'
        self.assertFalse(evidence.evaluate(document)['G0'])

    def test_actual_identity_matches_independent_target_in_both_paths(self):
        for entry in ('original', 'efi'):
            for key, value in [('source', 'ovmf'), ('instanceId', 'b' * 32), ('systemMarker', ''),
                               ('activeId', 'disk-b'), ('bcdSha256', 'f' * 64), ('parentChainSha256', None)]:
                with self.subTest(entry=entry, key=key):
                    document = trial()
                    document[entry][0]['actual'][key] = value
                    report = evidence.evaluate(document)
                    self.assertFalse(report['G1'])
                    self.assertIn(key, str(report[entry]['errors']))

    def test_no_alias_or_placeholder_target_even_when_actual_matches(self):
        for key, value in [('bcdSha256', 'global'), ('parentChainSha256', '0' * 64),
                           ('activeId', 'disk-b'), ('systemMarker', 'marker-b'), ('bcdSha256', 'b' * 64)]:
            with self.subTest(key=key, value=value):
                document = trial()
                document['targets']['a' * 32][key] = value
                for row in document['original'] + document['efi']:
                    if row['instanceId'] == 'a' * 32:
                        row['actual'][key] = value
                self.assertFalse(evidence.evaluate(document)['G1'])

    def test_g0_allows_one_target_but_g1_must_alternate_exactly_two(self):
        document = trial()
        for row in document['original'] + document['efi']:
            row['instanceId'] = 'a' * 32
            row['actual'].update(instanceId='a' * 32, **document['targets']['a' * 32])
            if row['entry'] == 'efi':
                row['preparedInstanceIds'] = ['a' * 32]
        self.assertFalse(evidence.evaluate(document)['G1'])
        del document['targets']['b' * 32]
        report = evidence.evaluate(document)
        self.assertTrue(report['G0'])
        self.assertFalse(report['G1'])

    def test_only_one_prepared_instance_and_no_skipped_checks(self):
        for prepared in (None, [], ['b' * 32], ['a' * 32, 'b' * 32]):
            with self.subTest(prepared=prepared):
                document = trial()
                document['efi'][0]['preparedInstanceIds'] = prepared
                self.assertFalse(evidence.evaluate(document)['G1'])
        for case in trial()['checks']:
            for replacement in (None, {'observed': 'skipped', 'evidenceId': 'skip'}):
                with self.subTest(case=case, replacement=replacement):
                    document = trial()
                    document['checks'][case] = replacement
                    report = evidence.evaluate(document)
                    self.assertTrue(report['G0'])
                    self.assertFalse(report['G1'])
                    self.assertIn(case, str(report['errors']))
        document = trial()
        document['checks']['replay']['evidenceId'] = 'check-cancel'
        self.assertFalse(evidence.evaluate(document)['G1'])

    def test_failed_boot_retains_slow_logo_even_without_desktop(self):
        document = trial()
        row = document['efi'][0]
        row.update(result='failed', reason='desktop timeout')
        row['video'].update(logoMs=17000, desktopMs=None)
        report = evidence.evaluate(document)['efi']
        self.assertEqual(report['clickToLogoMs']['worst'], 9000)
        self.assertEqual(report['failures'], 1)

    def test_bad_shapes_and_unrecognized_evidence_fail_closed(self):
        for key, value in [('environment', []), ('targets', {'bad': []}), ('checks', []),
                           ('original', [None] * 10), ('efi', 'skipped'), ('discarded', ['failed'])]:
            with self.subTest(key=key):
                document = trial()
                document[key] = value
                self.assertFalse(evidence.evaluate(document)['G1'])

    def test_invalid_json_or_duplicate_keys_are_input_errors(self):
        for raw in ('{', '[]', '{"efi": ["failed"], "efi": []}', '{"round":NaN}'):
            with self.subTest(raw=raw):
                result = subprocess.run([sys.executable, '-B', str(CLI), '-'], input=raw,
                                        capture_output=True, text=True)
                self.assertEqual(result.returncode, 2)
                self.assertNotIn('Traceback', result.stderr)
                self.assertFalse(result.stdout)


if __name__ == '__main__':
    unittest.main()
