"""Synthetic checker fixtures only; not Windows timing evidence."""

import json
from pathlib import Path
import subprocess
import sys
import unittest


def batch(platform='hardware'):
    rows = []
    for origin in ('factory', 'imported'):
        for mode in ('restore', 'persist'):
            for number in range(1, 11):
                name = f'{origin}-{mode}-{number}'
                rows.append(dict(origin=origin, mode=mode, round=number, sampleId=name,
                                 platform=platform, build='test-build', result='success',
                                 clipId='clip-' + name, start='home-click', logoKind='windows',
                                 t0LowerNs=1000000000, t3UpperNs=6000000000))
    return dict(platform=platform, build='test-build', ledger=[row['sampleId'] for row in rows],
                attempts=rows)


class T0LogoTest(unittest.TestCase):
    def check(self, document, status=1):
        script = Path(__file__).with_name('t0_logo_evidence.py')
        result = subprocess.run([sys.executable, '-B', str(script), '-'], text=True,
                                input=json.dumps(document), capture_output=True)
        self.assertEqual(result.returncode, status, result.stderr or result.stdout)
        report = json.loads(result.stdout)
        self.assertEqual(report['evidence'], 'unverified')
        return report

    def test_inclusive_limit_and_separate_groups(self):
        report = self.check(batch(), 0)
        self.assertEqual(set(report['groups']), {'factory-restore', 'factory-persist',
                                                'imported-restore', 'imported-persist'})
        for group in report['groups'].values():
            self.assertEqual((group['count'], group['worstMs']), (10, 5000))

    def test_one_nanosecond_over_cannot_be_averaged_away(self):
        data = batch()
        data['attempts'][39]['t3UpperNs'] += 1
        self.assertEqual(self.check(data)['groups']['imported-persist']['worstMs'], 5001)

    def test_vm_diagnostic_only(self):
        report = self.check(batch('vm'))
        self.assertTrue(report['timingMet'])
        self.assertEqual(report['platform'], 'vm')

    def test_bad_or_reused_observations(self):
        for key, value in [('start', 'efi'), ('logoKind', 'firmware'), ('result', 'fallback'),
                           ('clipId', ''), ('clipId', 'CLIP-FACTORY-RESTORE-1'), ('round', True),
                           ('t0LowerNs', False), ('t3UpperNs', 99), ('build', 'other'),
                           ('platform', 'vm'), ('mode', 'persist'), ('round', 2)]:
            with self.subTest(key=key, value=value):
                data = batch()
                data['attempts'][20][key] = value
                self.check(data)

    def test_incomplete_replaced_or_duplicate_attempts(self):
        for change in ('drop', 'extra', 'replace', 'reuse', 'missing', 'pool'):
            with self.subTest(change=change):
                data = batch()
                rows = data['attempts']
                if change == 'drop':
                    rows.pop()
                elif change == 'extra':
                    rows.append(rows[0])
                elif change == 'replace':
                    rows[5]['sampleId'] = 'retry'
                elif change == 'reuse':
                    data['ledger'][11] = rows[11]['sampleId'] = rows[0]['sampleId']
                elif change == 'missing':
                    del rows[7]['t3UpperNs']
                else:
                    for row in rows[30:]:
                        row['mode'] = 'restore'
                self.check(data)
