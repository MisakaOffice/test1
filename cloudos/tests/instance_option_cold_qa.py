"""Check the production short-path load option outside BootOrder using only disposable OVMF variables."""

import argparse
import os
import re
import shutil
import struct
import subprocess
import tempfile
from pathlib import Path

from bcd_lookup_qa import HERE, FIXED, INSTANCE, assets, boot, build_store, make_disk


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--tools', type=Path, default=HERE.parents[1] / '.tmp/layerboot-tools')
    args = parser.parse_args()
    tools = args.tools.resolve()
    evidence = Path(tempfile.mkdtemp(prefix='instance-option-cold-'))
    print(evidence, flush=True)
    with tempfile.TemporaryDirectory(prefix='instance-option-disk-') as temporary:
        work = Path(temporary)
        root = work / 'esp'
        windows = Path(os.environ['SystemRoot'])
        assets(root, windows, windows / 'Boot/EFI/bootmgfw.efi')
        target = Path('EFI/CloudOS/Instances') / ('a' * 32) / ('b' * 32)
        (root / target).mkdir(parents=True)
        shutil.move(root / INSTANCE / 'bootmgfw.efi', root / target / 'bootmgfw.efi')
        build_store(work / 'selected', 'INSTANCE')
        shutil.copyfile(work / 'selected', root / target / 'BCD')
        build_store(work / 'factory', 'FACTORY')
        shutil.copyfile(work / 'factory', root / FIXED / 'BCD')
        (root / 'startup.nsh').write_bytes(b'@echo -off\r\n')
        make_disk(work)
        subprocess.run(['go', 'test', './internal/factorynative', '-run', '^TestEmitDisposableInstanceOption$', '-count=1'],
                       cwd=HERE.parent / 'core', check=True, timeout=60,
                       env={**os.environ, 'GOWORK': 'off', 'CLOUDOS_TEST_INSTANCE_OPTION_DIR': str(work)})
        option = (work / 'option.bin').read_bytes()
        (evidence / 'option.bin').write_bytes(option)
        guid = '8be4df61-93ca-11d2-aa0d-00e098032b8c'
        script = ['@echo -off', 'fs0:', 'if exist done.txt then', 'echo QA-DEFAULT-RETURN',
                  'dmpstore BootNext', 'dmpstore BootOrder', 'reset -s', 'endif', 'echo SETUP > done.txt',
                  'dmpstore BootOrder', f'setvar Boot7E01 -guid {guid} -nv -bs -rt =H{option.hex()}',
                  f'setvar BootNext -guid {guid} -nv -bs -rt =H017E', 'dmpstore BootNext', 'dmpstore BootOrder', 'reset -s']
        from pyfatfs.PyFatFS import PyFatFS
        with PyFatFS(str(work / 'disk.raw'), offset=2048*512) as esp:
            esp.writebytes('startup.nsh', ('\r\n'.join(script)+'\r\n').encode())
        shutil.copyfile(tools / 'OVMF_VARS_4M.fd', work / 'vars.fd')
        original_order = None
        for phase in ('setup', 'selected', 'returned'):
            output = evidence / phase
            output.mkdir()
            boot(tools, work, output, preparing=phase != 'selected')
            log = re.sub(r'\x1b\[[0-9;=]*[A-Za-z]', '', (output / 'serial.txt').read_text(errors='replace'))
            orders = [bytes.fromhex(value) for value in re.findall(
                r"EFIGlobalVariable:BootOrder' DataSize = 0x[0-9A-Fa-f]+\s+00000000: ([0-9A-Fa-f ]+)\*", log)]
            if phase == 'setup':
                if not re.search(r"BootNext' DataSize = 0x02\s+00000000:\s+01 7E", log):
                    raise RuntimeError('BootNext setup failed; see setup serial')
                if len(orders) != 2 or not orders[0] or orders[0] != orders[1] or (0x7E01,) in struct.iter_unpack('<H', orders[0]):
                    raise RuntimeError('BootOrder changed or contains the test entry')
                original_order = orders[0]
            if phase == 'selected' and 'BdsDxe: starting Boot7E01' not in log:
                raise RuntimeError('firmware did not dispatch the unlisted instance entry')
            if phase == 'returned' and ('QA-DEFAULT-RETURN' not in log or 'BdsDxe: starting Boot7E01' in log):
                raise RuntimeError('did not return to the default EFI shell')
            missing_next = re.search(r'dmpstore: No matching variables found\.[^\n]*Name BootNext\b', log)
            if phase == 'returned' and (orders != [original_order] or not missing_next or "EFIGlobalVariable:BootNext' DataSize" in log):
                raise RuntimeError('BootOrder changed or BootNext was not consumed')
    print('Review selected/frame-25.png: expected QA-BCD-INSTANCE, never QA-BCD-FACTORY. No Windows OS disk.')


if __name__ == '__main__':
    main()
