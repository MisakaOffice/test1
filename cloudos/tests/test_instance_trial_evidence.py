import hashlib
import hmac
import json
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import Mock, patch

import instance_trial_evidence as evidence


class TrialEvidenceTest(unittest.TestCase):
    def test_offline_gate_refuses_lock_suspend_and_running(self):
        with tempfile.TemporaryDirectory() as work:
            folder = Path(work)
            for suffix in ('.lck', '.vmss', '.vmem'):
                flag = folder / ('trial' + suffix)
                flag.touch()
                with self.assertRaises(ValueError):
                    evidence.no_locks(folder)
                flag.unlink()
        for listing in ('', 'Total running VMs: 1', 'Total running VMs: 1\n' + str(evidence.TRIAL.with_suffix('.vmx'))):
            with self.assertRaises(ValueError):
                evidence.offline_listing(listing)
        evidence.offline_listing('Total running VMs: 0')

    def test_signed_catalog_and_instance_selection(self):
        key = b'x' * 32
        identifier = 'a' * 32
        state = {'poolId': 'b' * 32, 'instances': {identifier: {'instanceId': identifier, 'osType': 'windows'}}}
        raw = json.dumps(state).encode()
        signature = hmac.digest(key, b'cloudos-systemcatalog-v1\0' + raw, 'sha256').hex().encode()
        envelope = b'{"payload":' + raw + b',"hmacSha256":"' + signature + b'"}'
        self.assertEqual(evidence.verify_catalog(envelope, key), state)
        with self.assertRaises(ValueError):
            evidence.verify_catalog(envelope.replace(b'windows', b'linux'), key)
        self.assertEqual(evidence.select_instance(state, None)['instanceId'], identifier)
        with self.assertRaises(ValueError):
            evidence.select_instance(state, '../outside')

    def test_event_provider_identity_and_unicode(self):
        sample = ('<Events><Event xmlns="http://schemas.microsoft.com/win/2004/08/events/event"><System>'
                  '<Provider Name="Microsoft-Windows-Kernel-General"/><EventID>12</EventID><EventRecordID>23</EventRecordID>'
                  '<TimeCreated SystemTime="2026-12-08T00:00:00Z"/><Channel>System</Channel></System>'
                  '<EventData>启动</EventData></Event></Events>')
        self.assertEqual(evidence.event_summary(sample.encode('utf-16'))[0]['recordId'], 23)
        with self.assertRaises(ValueError):
            evidence.event_summary(sample.replace('Kernel-General', 'Other').encode())

    def test_collection_uses_registered_folder_and_rejects_alias(self):
        key, pool, identifier = b'k'*32, 'a'*32, 'b'*32
        row = {'name': 'Windows QA', 'osType': 'windows', 'instanceId': identifier,
               'artifacts': [{'name': name, 'role': role} for role, name in [('active','active.vhdx'), ('v0','base.vhdx')]]}
        payload = json.dumps({'poolId': pool, 'instances': {identifier: row}}).encode()
        mac = hmac.digest(key, evidence.SIGN + payload, 'sha256').hex().encode()
        signed = b'{"payload":'+payload+b',"hmacSha256":"'+mac+b'"}'
        seal = hmac.digest(key, evidence.SIGN+b'image-pool\0'+pool.encode(), 'sha256')
        parts = [{'number': index+1, 'offset_bytes': 512, 'size_bytes': 512} for index in range(4)]
        disk = Mock(size=4096)
        with (patch.object(evidence.reader, 'gpt', return_value={'disk_id': evidence.DISK_ID,'partitions':parts}),
              patch.object(evidence, 'ExtFS'), patch.object(evidence,'RangeStream'),
              patch.object(evidence.reader,'partition_ntfs',return_value=Mock(volume_name='WINCACHE')),
              patch.object(evidence.reader,'guest_record',return_value=Mock(listdir=Mock(return_value=['active.vhdx']))),
              patch.object(evidence.reader,'guest_bytes',return_value=seal),
              patch.object(evidence,'read_state',side_effect=lambda fs,path,limit: key if path.endswith('.key') else signed),
              patch.object(evidence,'measure') as measure):
            def result(segment): return {'chain':[{'mft_segment':segment}]}
            measure.side_effect = [result(1),result(2)]
            captured = evidence.collect(disk, identifier, [], Path('.'), False)
            self.assertEqual(captured['instanceId'], identifier)
            self.assertEqual(measure.call_args.args[1], 'CloudOS-Instances\\'+pool+'\\instances\\'+identifier)
            measure.side_effect = [result(1),result(1)]
            with self.assertRaisesRegex(ValueError,'alias'):
                evidence.collect(disk, identifier, [], Path('.'), False)

    def test_catalog_preflight_refuses_hive_before_cache_or_measurement(self):
        expected = '/var/lib/cloudos-imported-60184D56-1224-4004-8B00-182020261804/catalog.json'
        parts = [{'number': number, 'offset_bytes': 512, 'size_bytes': 512} for number in (1, 2, 3, 4)]
        with (patch.object(evidence.reader, 'gpt', return_value={'disk_id': evidence.DISK_ID, 'partitions': parts}),
              patch.object(evidence, 'ExtFS'), patch.object(evidence, 'RangeStream'),
              patch.object(evidence, 'read_state', return_value=b'regf' + bytes(508)) as read,
              patch.object(evidence.reader, 'partition_ntfs') as cache,
              patch.object(evidence, 'measure') as measure):
            with self.assertRaisesRegex(ValueError, 'catalog preflight.*REGF'):
                evidence.collect(Mock(size=4096), None, [], Path('.'), False)
            self.assertEqual([call.args[1] for call in read.call_args_list], [expected])
            cache.assert_not_called()
            measure.assert_not_called()

    def test_synthetic_sparse_cow_inherits_parent_and_refuses_foreign_hint(self):
        tool = evidence.REPO / '.tmp/layerboot-tools/qemu-2025/qemu-img.exe'
        if not tool.is_file():
            self.skipTest('qemu-img needed only to generate synthetic fixtures')
        with tempfile.TemporaryDirectory() as work:
            folder = Path(work)
            raw, parent, child = (folder / name for name in ('source.raw', 'ltsc.vmdk', 'trial.vmdk'))
            contents = b'parent evidence!' * 65536
            raw.write_bytes(contents)
            subprocess.run([tool, 'convert', '-f', 'raw', '-O', 'vmdk', raw, parent], check=True)
            subprocess.run([tool, 'create', '-q', '-f', 'vmdk', '-b', parent.name, '-F', 'vmdk', child.name], cwd=folder, check=True)
            original = hashlib.sha256(child.read_bytes()).digest()
            with parent.open('rb') as base, child.open('rb') as overlay:
                disk = evidence.open_chain(base, parent, overlay, child)
                self.assertEqual(disk.read(len(contents)), contents)
            self.assertEqual(hashlib.sha256(child.read_bytes()).digest(), original)
            with parent.open('rb') as base, child.open('rb') as overlay, self.assertRaises(ValueError):
                evidence.open_chain(base, folder / 'foreign.vmdk', overlay, child)
            qemu_io = tool.with_name('qemu-io.exe')
            subprocess.run([qemu_io, '-f', 'vmdk', '-c', 'write -P 0xa5 65536 65536', child.name], cwd=folder, check=True, capture_output=True)
            with parent.open('rb') as base, child.open('rb') as overlay:
                disk = evidence.open_chain(base, parent, overlay, child)
                self.assertEqual(disk.read(len(contents)), contents[:65536] + bytes([165])*65536 + contents[131072:])


if __name__ == '__main__':
    unittest.main()
