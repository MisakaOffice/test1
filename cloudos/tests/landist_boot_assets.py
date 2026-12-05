import hashlib
import json
import os
import sys
from pathlib import Path

from landist_reuse_readonly import ROOT, RangeStream, open_backup, reader, require

sys.path.insert(0, str(ROOT / '.tmp/ltsc-fresh-1600/menu/scratch/python'))
from pyfatfs.PyFatFS import PyFatBytesIOFS


def main():
    output = Path('E:/CloudOS-Landist-QA/reference-efi')
    require(os.name == 'nt' and output.resolve() == output and output.parent.is_dir(), 'invalid local QA directory')
    with open_backup('deploy-image-two-slot-01') as (_, disk):
        table = reader.gpt(disk, disk.size, 512, mirror=True)
        parts = table['partitions']
        require(table['disk_id'].lower() == '60184d56-1224-4004-8b00-182020261804' and parts[0]['id'].lower() == '7bb10829-997b-4fab-a951-e3d2e76b2bbb', 'unexpected reference disk or ESP')
        esp = RangeStream(disk, parts[0]['offset_bytes'], parts[0]['size_bytes'])
        require(not esp.writable(), 'reference ESP stream is not read-only')
        assets = {}
        with PyFatBytesIOFS(esp) as fs:
            for name, magic in [('bootmgfw.efi', b'MZ'), ('BCD', b'regf')]:
                matches = [entry for entry in fs.listdir('/EFI/Microsoft/Boot') if entry.casefold() == name.casefold()]
                require(len(matches) == 1, 'missing or ambiguous reference file ' + name)
                with fs.openbin('/EFI/Microsoft/Boot/' + matches[0], 'r') as source:
                    data = source.read((16 << 20) + 1)
                require(data.startswith(magic) and 4096 <= len(data) <= 16 << 20, 'invalid local reference: ' + name)
                assets[name] = data
    output.mkdir(exist_ok=True)
    for name, data in assets.items():
        path = output / name
        if path.exists():
            require(path.is_file() and not path.is_symlink() and path.read_bytes() == data, 'refusing to replace an existing file')
        else:
            with path.open('xb') as file:
                file.write(data)
    print(json.dumps({name: hashlib.sha256(data).hexdigest() for name, data in assets.items()}))


if __name__ == '__main__':
    main()
