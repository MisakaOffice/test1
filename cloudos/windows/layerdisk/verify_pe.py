import struct
import sys
from pathlib import Path


def verify(path):
    data = path.read_bytes()

    def read(fmt, offset):
        return struct.unpack_from("<" + fmt, data, offset)[0]

    assert data[:2] == b"MZ"
    pe = read("I", 0x3C)
    assert data[pe:pe + 4] == b"PE\0\0"
    coff = pe + 4
    optional = coff + 20
    assert read("H", coff) == 0x8664 and read("H", optional) == 0x20B
    assert read("H", optional + 68) == 1
    assert read("H", optional + 70) & 0x1E0 == 0x1E0
    checksum = 0
    for offset in range(0, len(data) - 1, 2):
        if offset not in (optional + 64, optional + 66):
            checksum += read("H", offset)
            checksum = (checksum & 0xFFFF) + (checksum >> 16)
    if len(data) % 2:
        checksum += data[-1]
    checksum = (checksum & 0xFFFF) + (checksum >> 16)
    assert read("I", optional + 64) == checksum + len(data), "invalid driver checksum"

    sections = []
    first_section = optional + read("H", coff + 16)
    for index in range(read("H", coff + 2)):
        offset = first_section + 40 * index
        virtual_size, address, raw_size, raw_offset = struct.unpack_from("<IIII", data, offset + 8)
        flags = read("I", offset + 36)
        assert flags & 0xA0000000 != 0xA0000000, "writable executable section"
        sections.append((address, raw_offset, min(virtual_size, raw_size), flags))

    def file_offset(rva):
        for address, start, length, flags in sections:
            if address <= rva < address + length:
                return start + rva - address, flags
        raise ValueError(f"RVA {rva:#x} outside file-backed sections")

    def directory(index):
        return struct.unpack_from("<II", data, optional + 112 + 8 * index)

    assert file_offset(read("I", optional + 16))[1] & 0x20000000
    assert directory(0) == (0, 0), "unexpected exports"
    assert directory(4) == (0, 0), "development binary unexpectedly signed"
    assert all(directory(5)), "missing relocations"
    load_rva, load_size = directory(10)
    assert load_size >= 96
    load, _ = file_offset(load_rva)
    assert read("Q", load + 88) != 0, "missing stack security cookie"

    imports = {}
    descriptor, _ = file_offset(directory(1)[0])
    while read("I", descriptor + 12):
        start, _ = file_offset(read("I", descriptor + 12))
        module = data[start:data.index(b"\0", start)].decode("ascii").lower()
        thunk, _ = file_offset(read("I", descriptor))
        names = set()
        while read("Q", thunk):
            start, _ = file_offset(read("Q", thunk))
            names.add(data[start + 2:data.index(b"\0", start + 2)].decode("ascii"))
            thunk += 8
        imports[module] = names
        descriptor += 20
    assert set(imports) == {"ntoskrnl.exe", "storport.sys"}, imports
    assert {"StorPortInitialize", "StorPortNotification"} <= imports["storport.sys"]
    assert {"ZwOpenFile", "ZwReadFile", "ZwWriteFile", "ZwFlushBuffersFile"} <= imports["ntoskrnl.exe"]
    print(f"{path.name}: unsigned x64 Native PE; checksum, GS, NX, ASLR, relocations and kernel imports verified")


if __name__ == "__main__":
    verify(Path(sys.argv[1]))
