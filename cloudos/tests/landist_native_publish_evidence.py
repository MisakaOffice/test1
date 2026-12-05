"""Read-only replay of a completed local Windows update/publish experiment; not an installation certificate."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import re


def require(value, message):
    if not value:
        raise ValueError(message)


def unique_offset(lines, expected):
    matches = [index for index, line in enumerate(lines) if line == expected]
    require(len(matches) == 1, f"missing or ambiguous event: {expected}")
    return matches[0]


def commit_record(lines, nonce, revision):
    begin = unique_offset(lines, f"LANDIST_PUBLISH_START:{nonce}")
    end = unique_offset(lines, f"LANDIST_PUBLISH_EXIT:{nonce}:0")
    require(end > begin and any(re.fullmatch(r"\[\s*[\d.]+\] reboot: Power down", line) for line in lines[end+1:]),
            "no orderly power-off after commit")
    records = [json.loads(line) for line in lines[begin+1:end] if line.startswith('{')]
    commits = [entry for entry in records if entry.get('action') == 'baseline-status' and entry.get('systemId') == 'win10-ltsc'
               and entry.get('publishedRevision') == revision and entry.get('draft') is False and entry.get('version') == 'V1'
               and entry.get('verification') == 'authenticated-catalog' and re.fullmatch('[a-f0-9]{64}', entry.get('publishedReleaseId', ''))]
    require(len(commits) == 1, "missing or ambiguous authenticated local publish")
    return commits[0]


def verified_source(offline, parent, latest, package):
    require(all(re.fullmatch('[a-f0-9]{24}', value) for value in (parent, latest)) and parent != latest,
            'two distinct Windows probes required')
    identities = [offline.get(key, '') for key in ('r1Ancestor', 'priorReleaseId', 'releaseId')]
    require(len(set(identities)) == 3 and all(re.fullmatch('[a-f0-9]{64}', value) for value in
            (*identities, package, offline.get('baseSha256', ''), offline.get('publishedSHA256', ''))), 'invalid source identity')
    require(offline.get('publishedGeneration') == 3 and offline.get('readOnlyNoReplay') is True and offline.get('draft') is False
            and isinstance(offline.get('publishedBytes'), int) and not isinstance(offline['publishedBytes'], bool) and offline['publishedBytes'] > 0
            and offline.get('marker') == f'CloudOS LAN final RC QA r3 {latest}'
            and offline.get('inheritedMarker') == f'CloudOS LAN final RC QA r2 {parent}', 'uncommitted source or wrong Windows content')
    for name in ('version-3.vhdx', 'blank-3.vhdx'):
        info = offline.get('p4DenseFiles', {}).get(name, {})
        require(info.get('runlistHolesBytes') == 0 and int(info['fileFlagsHex'], 16) & 0x4a00 == 0
                and int(info['unnamedDataFlagsHex'], 16) == 0, 'source is missing its dense NTFS allocation proof')
    return dict(revision=3, releaseId=identities[2], parentReleaseId=identities[1], r1Ancestor=identities[0],
                baseSha256=offline['baseSha256'], v1Bytes=offline['publishedBytes'], v1Sha256=offline['publishedSHA256'],
                sourcePackage=package, r2Nonce=parent, r3Nonce=latest)


def replay(nonce, revision, bundle, dense=False):
    from landist_rc_vmware import candidate_snapshot, guarded_parent
    from landist_windows_loopback import backing_chain, dense_r2, guest_poweroff, package_pin, paths, report_path, verify_content
    from landist_windows_smoke import inventory

    folder, vmx = paths(nonce, dense)
    disk = folder / 'rc1-child.vmdk'
    require(os.path.normcase(vmx) not in inventory() and not list(folder.glob('*.lck')) and not list(folder.glob('*.vmss')),
            'requires a fully powered-off isolated QA child')
    boot = json.loads(report_path(nonce, dense).read_bytes())
    require(boot['nonce'] == nonce and Path(boot['scratch']) == folder and boot['outcome'] == 'probe-shutdown'
            and boot['retainedR1Unchanged'] is True, 'guest did not complete its probe')
    if dense:
        logs = [path.read_bytes() for path in folder.glob('vmware*.log') if path.stat().st_size <= 2 << 20]
        require(sum(guest_poweroff(raw.decode('utf-8', 'replace'), boot['loopback']['vmxPID']) for raw in logs) == 1,
                'no unambiguous guest-initiated poweroff for this VMX process')
    else:
        require(boot['poweredOffBeforeCleanup'] is True, 'guest poweroff not confirmed')
    require(boot['packageSha256'] == package_pin(dense)[1], 'boot evidence belongs to a different package')
    if dense:
        require(boot['targetRevision'] == revision and
                (revision == 3 or boot.get('p3InstallVerified') is True), 'no matching corrected-package run')
    archive, manifest, _ = candidate_snapshot(bundle, boot['packageSha256'], target_bound=True)
    windows = (folder / 'windows.log').read_text(encoding='utf-8', errors='replace').splitlines()
    started = unique_offset(windows, f'LANDIST_FINAL_UPDATE_EXIT:{nonce}:0')
    mark = boot['windowsMarker']
    require(re.fullmatch(rf'LANDIST_WINDOWS:{nonce}:r{revision}:nativeVhd=True:marker=True:explorer=[1-9]\d*'
                         + (r':inherited=[a-f0-9]{24}' if revision == 3 else ''), mark)
            and unique_offset(windows, mark) > started, 'missing in-guest native desktop proof')
    committed = commit_record((folder / 'publish.log').read_text(encoding='utf-8', errors='replace').splitlines(), nonce, revision)
    with guarded_parent():
        backing_chain(disk)
        options = {'dense': dense}
        if dense and revision == 3:
            prior = boot['priorNonce']
            options.update(prior_nonce=prior, prior_release=dense_r2(prior, dense)[0])
            require(boot['priorReleaseId'] == options['prior_release'] and mark.endswith(':inherited=' + prior),
                    'guest did not inherit the independently published predecessor')
        offline = verify_content(disk, nonce, revision, revision=revision, **options)
    require(offline['releaseId'] == committed['publishedReleaseId'] and not offline['draft'], 'offline catalog and guest commit disagree')
    evidence = {'scope': 'native-source-publish-only', 'nonce': nonce, 'revision': revision, 'sourcePackage': hashlib.sha256(archive).hexdigest(),
                'runtime': manifest['inputs']['usr/local/libexec/cloudos-runtime'], 'disk': str(disk), 'nativeGuest': mark, 'offline': offline}
    if dense == 'settle' and revision == 3:
        evidence['sourceAttestation'] = verified_source(offline, boot['priorNonce'], nonce, evidence['sourcePackage'])
    return evidence


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('nonce')
    parser.add_argument('revision', type=int, choices=(2, 3))
    parser.add_argument('registered_package', type=Path)
    variant = parser.add_mutually_exclusive_group()
    variant.add_argument('--dense', dest='dense', action='store_const', const=True, help='verify RC-native-dense-03')
    variant.add_argument('--settle', dest='dense', action='store_const', const='settle', help='verify RC-native-settle-04')
    parser.add_argument('--output', type=Path, help='also save the verified JSON report to a new file (no overwrite)')
    args = parser.parse_args()
    result = json.dumps(replay(args.nonce, args.revision, args.registered_package, args.dense), indent=2)
    if args.output:
        with args.output.open('x', encoding='utf-8', newline='\n') as output:
            output.write(result + '\n')
    print(result)
