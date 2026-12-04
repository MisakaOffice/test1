import argparse
import json
import re
from pathlib import Path


LAYERS = ('base.vhdx', 'version-1.vhdx', 'version-2.vhdx', 'active.vhdx')
MARKER = 'GUI-NATIVE-20261204-1820'
SHUTDOWN = 'The guest has requested that the virtual machine be powered off.'
SERIAL_PASS = re.compile(
    rf'{MARKER} phase=keep result=PASS windows=EnterpriseS 21H2 build=19044\.(?P<ubr>\d+) '
    r'ui=zh-CN computer=CL-LTSC-1820 explorerPid=(?P<pid>[1-9]\d*) session=(?P<session>[1-9]\d*) '
    r'marker=present nativeVhd=true'
)


def need(condition, message):
    if not condition:
        raise ValueError(message)


def check_chain(layers, *, before_boot):
    need(tuple(layer['name'] for layer in layers) == LAYERS, 'unexpected chain order')
    need(len({layer['mft_segment'] for layer in layers}) == len(layers), 'NTFS records are not distinct')
    need(not layers[0].get('parent_locator_relative') and not layers[0].get('parent_linkage'), 'base has a parent')
    for parent, child in zip(layers, layers[1:]):
        name = child['name']
        need(child.get('parent_locator_relative') == '.\\' + parent['name'] and
             child.get('parent_linkage') == parent['data_write_guid'], f'{name}: incorrect parent locator or linkage')
        if name == 'version-2.vhdx' or (name == 'active.vhdx' and before_boot):
            need(child.get('bat_all_zero') is True, f'{name}: not an empty child')


def check_serial(serial):
    lines = serial.splitlines()
    passes = [match for line in lines if (match := SERIAL_PASS.fullmatch(line))]
    need(len(passes) == 1 and not any('result=FAIL' in line for line in lines),
         'expected one successful LTSC native VHD/Explorer/marker serial record')
    return {key: int(value) for key, value in passes[0].groupdict().items()}


def check_boot(boot, log, target):
    lines = [line for line in log.splitlines() if 'About to do EFI boot: ' in line or SHUTDOWN in line]
    need(lines == boot['vmware'], 'boot record and VMware log disagree')
    need([line.split('About to do EFI boot: ', 1)[1] for line in lines if 'About to do EFI boot: ' in line] == [target],
         f'expected only EFI boot from {target}')
    need(boot['guestStopped'] is True and lines and SHUTDOWN in lines[-1], 'no verified graceful shutdown')
    elapsed = boot['hostEndNs'] - boot['hostStartNs']
    need(0 < elapsed <= 75_000_000_000, 'boot exceeds the 75-second observation cap')


def verify(folder):
    def load(name):
        return json.loads((folder / name).read_text(encoding='utf-8'))

    initial, before, after = (load(name) for name in ('preflight.json', 'before-windows.json', 'after-windows.json'))
    need(initial['gpt'] == before['gpt'] == after['gpt'] and initial['gpt']['backup_verified'] is True,
         'offline GPT observations disagree')
    check_chain(before['layers'], before_boot=True)
    check_chain(after['layers'], before_boot=False)
    retained_keys = ('mft_segment', 'mft_sequence', 'bytes', 'data_write_guid', 'sha256')
    need(re.fullmatch(r'[0-9a-f]{64}', initial['layers'][1]['sha256']) and
         all(initial['layers'][1][key] == before['layers'][1][key] == after['layers'][1][key] for key in retained_keys),
         'marked original active was not retained byte-for-byte as version-1')
    for pre, post in zip(before['layers'], after['layers']):
        keys = ('mft_segment', 'mft_sequence') if pre['name'] == 'active.vhdx' else ('mft_segment', 'mft_sequence', 'data_write_guid', 'bytes')
        need(all(pre[key] == post[key] for key in keys), f"{pre['name']}: layer identity changed")
    need(after['layers'][-1]['bytes'] > before['layers'][-1]['bytes'], 'no native guest writes observed on the new leaf')
    for report in (before, after):
        need(report['layers'][0]['windows']['marker']['exists'] is False and
             all(report['layers'][index]['windows']['marker']['contents'] == MARKER for index in (1, 3)),
             'marker provenance differs from the retained version-1 fixture')

    pe, windows = (load(name) for name in ('pe-boot.json', 'windows-boot.json'))
    need(pe['vmx'] == windows['vmx'] and pe['hostEndNs'] < windows['hostStartNs'], 'inconsistent VM or boot sequence')
    check_boot(pe, (folder / 'pe-vmware.log').read_text(encoding='utf-8'), 'EFI VMware Virtual SATA CDROM Drive (1.0)')
    windows_log = (folder / 'windows-vmware.log').read_text(encoding='utf-8')
    check_boot(windows, windows_log, 'Windows Boot Manager')
    need(not re.search(r'\b(?:sata|scsi|nvme|ide)\d+:\d+\.\S+\s*=\s*"[^"]*(?:cdrom|\.iso")', windows_log, re.I),
         'Windows VM configuration includes optical media')
    serial = check_serial((folder / 'windows-serial.log').read_text(encoding='ascii'))
    guest = after['guest']
    need(guest['ok'] is True and guest['runId'] == MARKER and guest['phase'] == 'keep' and
         guest['boot']['nativeVhd'] is True and guest['marker']['contents'] == MARKER and
         guest['windows']['ubr'] == serial['ubr'] and guest['explorer']['pid'] == serial['pid'] and
         guest['explorer']['sessionId'] == guest['explorer']['consoleSessionId'] == serial['session'] and
         guest['explorer']['desktop'] == 'Default' and guest['explorer']['windowStation'] == 'WinSta0',
         'serial and offline guest receipt disagree')
    return serial


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description='Read-only consistency check for an isolated LTSC V2 chain QA evidence folder.')
    parser.add_argument('folder', type=Path)
    try:
        confirmed = verify(parser.parse_args().folder)
    except (ValueError, OSError, KeyError, TypeError) as error:
        parser.exit(1, f'LTSC V2 chain evidence rejected: {error}\n')
    print(f"LTSC V2 native-boot evidence consistent: Explorer PID {confirmed['pid']}, console session {confirmed['session']}")
