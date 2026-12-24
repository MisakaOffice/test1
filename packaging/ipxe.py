import hashlib
import io
from pathlib import Path
import tarfile
import tempfile
import urllib.request


CACHE = Path(__file__).resolve().parents[1] / '.tmp/ipxe'
POOL = 'https://deb.debian.org/debian/pool/main/i/ipxe/'
UPSTREAM = '1.21.1+git20250501.dad20602'
BASE = f'ipxe_{UPSTREAM}+dfsg'
DEB = BASE + '-1_all.deb'
ORIG = BASE + '.orig.tar.xz'
DSC = BASE + '-1.dsc'
PATCHES = BASE + '-1.debian.tar.xz'
PINS = {
    DEB: 'eeaca79dbde0fb86c102bf1d362c6f6a67ed0ddab38b3dd12e1b332339f5dd99',
    ORIG: 'd11c3fdca632eef46f877be0a0e059b2a6b25febbd51e632192260384871dc7c',
    DSC: '879bd5d656fb064bd60cd5fd4ca5803c1eae90c26bf1c95f8e641098fe8c6f57',
    PATCHES: '85d41a1587bf300f3b060d17516d6dc2b9efade2fc621e15d0ca1eb3e8de7f08',
}
BOOT_HASHES = {
    'ipxe.efi': '6095eb23f4173674a3dc124a2a6d3cdeed514172793306a10d525f57b97cdc6a',
    'undionly.kpxe': '391bfe580ec9f823d046ee390765d6c389f482b9a8b9fae0f90871cd8ff57828',
}
LICENSES = ('COPYING', 'COPYING.GPLv2', 'COPYING.UBDL')
PATHS = tuple('netboot/' + name for name in BOOT_HASHES) + tuple(
    'ipxe/' + name for name in (*LICENSES, 'copyright', 'SOURCE.txt', ORIG, DSC, PATCHES))


def verify(name, data, digest):
    if hashlib.sha256(data).hexdigest() != digest:
        raise ValueError(f'SHA256 mismatch: {name}; expected {digest}')


def cached(cache, name, digest):
    path = cache / name
    if path.exists():
        data = path.read_bytes()
        verify(path, data, digest)
        return data
    cache.mkdir(parents=True, exist_ok=True)
    print(f'Downloading {POOL}{name}', flush=True)
    with urllib.request.urlopen(POOL + name, timeout=90) as response:
        data = response.read(4 * 1024 * 1024)
    verify(name, data, digest)
    with tempfile.TemporaryDirectory(dir=cache) as work:
        temp = Path(work) / name
        temp.write_bytes(data)
        temp.replace(path)
    return data


def data_tar(raw):
    archive = io.BytesIO(raw)
    if archive.read(8) != b'!<arch>\n':
        raise ValueError('Invalid iPXE Debian archive')
    while header := archive.read(60):
        if header[58:] != b'`\n':
            raise ValueError('Invalid Debian member header')
        size = int(header[48:58])
        if header[:16].strip().rstrip(b'/') == b'data.tar.xz':
            return archive.read(size)
        archive.seek(size + size % 2, io.SEEK_CUR)
    raise ValueError('Missing iPXE data.tar.xz')


def member(archive, name):
    info = archive.getmember(name)
    if not info.isfile():
        raise ValueError(f'Expected regular file: {name}')
    return archive.extractfile(info).read()


def payload(cache=CACHE):
    inputs = {name: cached(cache, name, digest) for name, digest in PINS.items()}
    files = {'ipxe/' + name: inputs[name] for name in (ORIG, DSC, PATCHES)}
    with tarfile.open(fileobj=io.BytesIO(data_tar(inputs[DEB])), mode='r:xz') as archive:
        files['netboot/ipxe.efi'] = member(archive, './usr/lib/ipxe/ipxe-amd64.efi')
        files['netboot/undionly.kpxe'] = member(archive, './usr/lib/ipxe/undionly.kpxe')
        files['ipxe/copyright'] = member(archive, './usr/share/doc/ipxe/copyright')
    for name, digest in BOOT_HASHES.items():
        verify(name, files['netboot/' + name], digest)
    with tarfile.open(fileobj=io.BytesIO(inputs[ORIG]), mode='r:xz') as archive:
        for name in LICENSES:
            files['ipxe/' + name] = member(archive, f'ipxe-{UPSTREAM}/{name}')
    notice = ('Unmodified Debian iPXE: ipxe-amd64.efi (as ipxe.efi) and undionly.kpxe.\n'
              'See copyright and COPYING files for licensing. Corresponding source is included.\n'
              f'Unpack on Debian with: dpkg-source -x {DSC}\n\nSHA256 and upstream files:\n')
    files['ipxe/SOURCE.txt'] = (notice + ''.join(f'{digest}  {POOL}{name}\n' for name, digest in PINS.items())).encode()
    return files


if __name__ == '__main__':
    assets = payload()
    print(CACHE)
    for filename in BOOT_HASHES:
        print(hashlib.sha256(assets['netboot/' + filename]).hexdigest(), filename)
