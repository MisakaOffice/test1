import unittest

from landist_native_publish_evidence import commit_record, verified_source


class PublishEvidenceTest(unittest.TestCase):
    def test_source_attestation_requires_an_authenticated_dense_r3_and_matching_markers(self):
        parent, latest = '1' * 24, '2' * 24
        offline = dict(releaseId='3' * 64, r1Ancestor='4' * 64, priorReleaseId='5' * 64, baseSha256='6' * 64,
                       publishedBytes=4194304, publishedSHA256='7' * 64, draft=False, readOnlyNoReplay=True,
                       publishedGeneration=3, marker=f'CloudOS LAN final RC QA r3 {latest}',
                       inheritedMarker=f'CloudOS LAN final RC QA r2 {parent}', p4DenseFiles={
                           name: {'runlistHolesBytes': 0, 'fileFlagsHex': '0x0020', 'unnamedDataFlagsHex': '0x0000'}
                           for name in ('version-3.vhdx', 'blank-3.vhdx')})
        attest = verified_source(offline, parent, latest, '8' * 64)
        self.assertEqual(attest['r3Nonce'], latest)
        self.assertEqual(attest['v1Sha256'], offline['publishedSHA256'])
        for invalid in ({'publishedBytes': True}, {'p4DenseFiles': {}}, {'publishedGeneration': 2}, {'draft': True},
                        {'inheritedMarker': offline['marker']}, {'releaseId': offline['priorReleaseId']}):
            with self.subTest(invalid=invalid), self.assertRaises(ValueError):
                verified_source(offline | invalid, parent, latest, '8' * 64)

    def test_requires_commit_readback_before_end_of_same_run(self):
        nonce = "a" * 24
        release = "1" * 64
        begin = f"LANDIST_PUBLISH_START:{nonce}"
        record = ('{"action":"baseline-status","systemId":"win10-ltsc","publishedRevision":2,"publishedReleaseId":"' +
                  release + '","verification":"authenticated-catalog","draft":false,"version":"V1"}')
        end = f"LANDIST_PUBLISH_EXIT:{nonce}:0"
        power = "[ 23.123] reboot: Power down"
        self.assertEqual(commit_record([begin, record, end, power], nonce, 2)["publishedReleaseId"], release)
        for lines in ([begin, end, record, power], [begin, record, power], [begin, record, end],
                      [begin, record, record, end, power], [begin, record.replace('false', 'true'), end, power],
                      [begin, record, end.replace(nonce, 'b' * 24), power]):
            with self.subTest(lines=lines), self.assertRaises(ValueError):
                commit_record(lines, nonce, 2)
