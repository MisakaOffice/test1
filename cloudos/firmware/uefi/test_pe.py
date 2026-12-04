import struct
import sys
from pathlib import Path


def verify(path, subsystem):
    data = path.read_bytes()
    assert data[:2] == b"MZ", path
    pe, = struct.unpack_from("<I", data, 0x3C)
    assert data[pe:pe + 4] == b"PE\0\0", path
    machine, sections, _, _, _, optional_size, characteristics = struct.unpack_from("<HHIIIHH", data, pe + 4)
    assert machine == 0x8664 and characteristics & 2 and not characteristics & 1, path
    optional = pe + 24
    assert struct.unpack_from("<H", data, optional)[0] == 0x20B, path
    assert struct.unpack_from("<H", data, optional + 68)[0] == subsystem, path
    entry, = struct.unpack_from("<I", data, optional + 16)
    directories, = struct.unpack_from("<I", data, optional + 108)
    assert directories >= 6 and optional_size >= 112 + 6 * 8, path
    imports = struct.unpack_from("<II", data, optional + 112 + 8)
    reloc, reloc_size = struct.unpack_from("<II", data, optional + 112 + 5 * 8)
    assert imports == (0, 0) and reloc and reloc_size >= 12, path

    entry_executable = False
    have_reloc = False
    for index in range(sections):
        start = optional + optional_size + 40 * index
        size, address, raw_size, raw_address = struct.unpack_from("<IIII", data, start + 8)
        flags, = struct.unpack_from("<I", data, start + 36)
        assert raw_address + raw_size <= len(data), path
        if address <= entry < address + size and flags & 0x20000000:
            entry_executable = True
        if address <= reloc and reloc + reloc_size <= address + raw_size:
            pos = raw_address + reloc - address
            end = pos + reloc_size
            while pos < end:
                _, block_size = struct.unpack_from("<II", data, pos)
                assert block_size >= 8 and block_size % 4 == 0 and pos + block_size <= end, path
                for fixup in range(pos + 8, pos + block_size, 2):
                    kind = struct.unpack_from("<H", data, fixup)[0] >> 12
                    assert kind in (0, 10), path
                    have_reloc |= kind == 10
                pos += block_size
    assert entry_executable and have_reloc, path
    return data


app, driver = map(Path, sys.argv[1:])
app_data = verify(app, 10)
driver_data = verify(driver, 11)
assert driver_data in app_data, "boot service driver is not embedded in the application"
print("x64 EFI application and embedded boot service driver passed PE checks")
