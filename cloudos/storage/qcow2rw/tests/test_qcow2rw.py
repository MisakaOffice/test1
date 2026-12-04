import ctypes as c
import hashlib
import os
from pathlib import Path
import shlex
import shutil
import struct
import subprocess
import tempfile
import unittest


CLUSTER = 65536
SECTOR = 512
L1_SPAN = (CLUSTER // 8) * CLUSTER
SIZE = L1_SPAN + 2 * CLUSTER + SECTOR
COPIED = 1 << 63
OFFSET_MASK = 0x00FFFFFFFFFFFE00
FREE = -3
STOPPED = -4
RW = Path(__file__).resolve().parents[1]
READER = RW.parents[1] / "firmware" / "qcow2"

Read = c.CFUNCTYPE(c.c_int, c.c_void_p, c.c_uint64, c.c_void_p, c.c_size_t)
Write = c.CFUNCTYPE(c.c_int, c.c_void_p, c.c_uint64, c.c_void_p, c.c_size_t)
Extend = c.CFUNCTYPE(c.c_int, c.c_void_p, c.c_uint64)
Flush = c.CFUNCTYPE(c.c_int, c.c_void_p)


class Disk(c.Structure):
    pass


Disk._fields_ = [
    ("virtual_size", c.c_uint64), ("backing_name", c.c_char * 256),
    ("parent", c.POINTER(Disk)), ("fetch", Read), ("ctx", c.c_void_p),
    ("file_size", c.c_uint64), ("l1_offset", c.c_uint64),
    ("l1_bytes", c.c_uint64), ("refcount_offset", c.c_uint64),
    ("refcount_bytes", c.c_uint64), ("cluster_bits", c.c_uint),
    ("version", c.c_uint), ("refcount_order", c.c_uint),
]


class IO(c.Structure):
    _fields_ = [("write_at", Write), ("extend", Extend), ("flush", Flush),
                ("max_file_size", c.c_uint64)]


class Writer(c.Structure):
    _fields_ = [("leaf", Disk), ("ancestors", Disk * 2), ("io", IO),
                ("work", c.c_void_p), ("next_free", c.c_uint64), ("ready", c.c_int)]


def symbol(module, name, arguments, result=c.c_int):
    function = getattr(module, name)
    function.argtypes, function.restype = arguments, result
    return function


class Core:
    def __init__(self, module):
        self.open_disk = symbol(module, "cq_open", [c.POINTER(Disk), Read, c.c_void_p, c.c_uint64])
        self.read_disk = symbol(module, "cq_read", [c.POINTER(Disk), c.c_uint64, c.c_void_p, c.c_size_t])
        self.workspace = symbol(module, "cq_rw_workspace_size", [c.c_uint64], c.c_size_t)
        self.open = symbol(module, "cq_rw_open", [c.POINTER(Writer), c.POINTER(Disk), c.POINTER(IO),
                                                c.c_void_p, c.c_size_t])
        self.read = symbol(module, "cq_rw_read", [c.POINTER(Writer), c.c_uint64, c.c_void_p, c.c_size_t])
        self.write = symbol(module, "cq_rw_write", [c.POINTER(Writer), c.c_uint64, c.c_void_p, c.c_size_t])
        self.flush = symbol(module, "cq_rw_flush", [c.POINTER(Writer)])


class Backing:
    def __init__(self, path, writable=False):
        self.file = path.open("r+b" if writable else "rb", buffering=0)
        self.size = os.fstat(self.file.fileno()).st_size
        self.events = []
        self.errors = []

    def read(self, offset, length):
        self.file.seek(offset)
        return self.file.read(length)

    def write(self, offset, data):
        assert offset >= 0 and offset + len(data) <= self.size
        self.events.append(("write", offset, len(data)))
        self.file.seek(offset)
        assert self.file.write(data) == len(data)

    def extend(self, size):
        assert size > self.size
        self.events.append(("extend", size))
        self.file.truncate(size)
        self.size = size

    def flush(self):
        self.events.append(("flush",))
        os.fsync(self.file.fileno())


class PowerCut(Exception):
    pass


class FaultBacking:
    def __init__(self, data, fail_at=0, persist=False):
        self.image = bytearray(data)
        self.durable = bytes(data)
        self.size = len(data)
        self.fail_at = fail_at
        self.persist = persist
        self.events = []
        self.errors = []

    def step(self, event):
        self.events.append(event)
        return len(self.events) == self.fail_at

    def sync(self):
        self.durable = bytes(self.image)

    def read(self, offset, length):
        return bytes(self.image[offset:offset + length])

    def write(self, offset, data):
        assert offset >= 0 and offset + len(data) <= self.size
        failed = self.step(("write", offset, len(data)))
        if failed:
            if self.persist:
                partial = max(1, len(data) // 2)
                self.image[offset:offset + partial] = data[:partial]
                self.sync()
            raise PowerCut
        self.image[offset:offset + len(data)] = data

    def extend(self, size):
        assert size > self.size
        if self.step(("extend", size)):
            if self.persist:
                self.image.extend(bytes((size - self.size) // 2))
                self.sync()
            raise PowerCut
        self.image.extend(bytes(size - self.size))
        self.size = size

    def flush(self):
        if self.step(("flush",)):
            if self.persist:
                self.sync()
            raise PowerCut
        self.sync()


class SparseBacking(FaultBacking):
    def __init__(self, data, size):
        super().__init__(b"")
        self.size = size
        self.clusters = {offset // CLUSTER: bytearray(data[offset:offset + CLUSTER].ljust(CLUSTER, b"\0"))
                         for offset in range(0, len(data), CLUSTER)}

    def sync(self):
        pass

    def read(self, offset, length):
        assert offset >= 0 and offset + length <= self.size
        data = bytearray()
        while length:
            cluster, start = divmod(offset, CLUSTER)
            chunk = min(length, CLUSTER - start)
            block = self.clusters.get(cluster)
            data.extend(bytes(chunk) if block is None else block[start:start + chunk])
            offset += chunk
            length -= chunk
        return bytes(data)

    def write(self, offset, data):
        assert offset >= 0 and offset + len(data) <= self.size
        self.events.append(("write", offset, len(data)))
        cursor = 0
        while cursor < len(data):
            cluster, start = divmod(offset + cursor, CLUSTER)
            chunk = min(len(data) - cursor, CLUSTER - start)
            block = self.clusters.setdefault(cluster, bytearray(CLUSTER))
            block[start:start + chunk] = data[cursor:cursor + chunk]
            cursor += chunk

    def extend(self, size):
        assert size > self.size
        self.events.append(("extend", size))
        self.size = size

    def materialize(self, path):
        path.touch()
        if os.name == "nt":
            from ctypes import wintypes
            import msvcrt

            control = c.WinDLL("kernel32", use_last_error=True).DeviceIoControl
            control.argtypes = [wintypes.HANDLE, wintypes.DWORD, c.c_void_p, wintypes.DWORD,
                                c.c_void_p, wintypes.DWORD, c.POINTER(wintypes.DWORD), c.c_void_p]
            control.restype = wintypes.BOOL
        with path.open("r+b") as stream:
            if os.name == "nt":
                returned = wintypes.DWORD()
                fsctl_set_sparse = 0x000900C4
                if not control(msvcrt.get_osfhandle(stream.fileno()), fsctl_set_sparse, None, 0,
                               None, 0, c.byref(returned), None):
                    raise c.WinError(c.get_last_error())
            stream.truncate(self.size)
            for cluster, block in self.clusters.items():
                stream.seek(cluster * CLUSTER)
                stream.write(block[:self.size - cluster * CLUSTER])


class Chain:
    def __init__(self, core, base, middle, leaf):
        self.core = core
        self.disks = (Disk * 3)()
        self.layers = (base, middle, leaf)
        self.readers = []
        self.disk_results = []
        for index, backend in enumerate(self.layers):
            callback = self.read_callback(backend)
            self.readers.append(callback)
            result = core.open_disk(c.byref(self.disks[index]), callback, index + 1, backend.size)
            self.disk_results.append(result)
            if index:
                self.disks[index].parent = c.pointer(self.disks[index - 1])
        self.writer = Writer()

    @staticmethod
    def read_callback(backend):
        @Read
        def callback(_ctx, offset, out, length):
            try:
                data = backend.read(offset, length)
                if len(data) != length:
                    return -1
                c.memmove(out, data, length)
                return 0
            except Exception as error:
                backend.errors.append(error)
                return -1

        return callback

    def open(self, limit=None, workspace_bytes=None):
        leaf = self.layers[-1]

        def guarded(function, *args):
            try:
                function(*args)
                return 0
            except PowerCut:
                return -1
            except Exception as error:
                leaf.errors.append(error)
                return -1

        self.io = IO(Write(lambda ctx, offset, data, length:
                           guarded(leaf.write, offset, c.string_at(data, length)) if ctx == 3 else -1),
                     Extend(lambda ctx, size: guarded(leaf.extend, size) if ctx == 3 else -1),
                     Flush(lambda ctx: guarded(leaf.flush) if ctx == 3 else -1),
                     limit if limit is not None else leaf.size + 16 * CLUSTER)
        size = self.core.workspace(leaf.size) if workspace_bytes is None else workspace_bytes
        self.buffer = c.create_string_buffer(size)
        return self.core.open(c.byref(self.writer), c.byref(self.disks[2]), c.byref(self.io), self.buffer, size)

    def write(self, offset, length, pattern):
        return self.core.write(c.byref(self.writer), offset, bytes([pattern]) * length, length)

    def read(self, offset, length):
        data = c.create_string_buffer(length)
        result = self.core.read(c.byref(self.writer), offset, data, length)
        return result, data.raw

    def flush(self):
        return self.core.flush(c.byref(self.writer))


def unsigned(data, offset, length=8):
    return int.from_bytes(data[offset:offset + length], "big")


def store(data, offset, value, length=8):
    data[offset:offset + length] = value.to_bytes(length, "big")


class WriteTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.qemu_img = shutil.which("qemu-img")
        cls.qemu_io = shutil.which("qemu-io")
        if not cls.qemu_img or not cls.qemu_io:
            raise RuntimeError("put qemu-img and qemu-io on PATH")
        temporary = tempfile.TemporaryDirectory(prefix="cloudos-qcow2rw-build-")
        cls.addClassCleanup(temporary.cleanup)
        build = Path(temporary.name)
        module = build / ("qcow2rw.dll" if os.name == "nt" else "qcow2rw.so")
        env = dict(os.environ, ZIG_LOCAL_CACHE_DIR=str(build / "local-cache"),
                   ZIG_GLOBAL_CACHE_DIR=str(build / "global-cache"))
        command = shlex.split(os.environ.get("CC", "cc"))
        flags = ["-std=c11", "-Wall", "-Wextra", "-Werror", "-pedantic", "-O2", "-ffreestanding",
                 "-fno-builtin", "-shared", "-fPIC"]
        subprocess.run([*command, *flags, str(READER / "qcow2.c"), str(RW / "qcow2rw.c"),
                        "-o", str(module)], cwd=build, env=env, check=True)
        library = c.CDLL(str(module))
        if os.name == "nt":
            from _ctypes import FreeLibrary
            cls.addClassCleanup(FreeLibrary, library._handle)
        cls.core = Core(library)

    def setUp(self):
        directory = tempfile.TemporaryDirectory(prefix="cloudos-qcow2rw-images-")
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name)
        self.create("base.qcow2", size=SIZE)
        self.qio("base.qcow2", f"write -P 0x41 0 {4 * CLUSTER}",
                 f"write -P 0x45 {L1_SPAN - CLUSTER} {2 * CLUSTER}",
                 f"write -P 0x46 {SIZE - SECTOR} {SECTOR}")
        self.create("middle.qcow2", "base.qcow2")
        self.qio("middle.qcow2", f"write -P 0x42 {CLUSTER} {CLUSTER}",
                 f"write -z {3 * CLUSTER} {CLUSTER}")
        self.create("leaf.qcow2", "middle.qcow2")
        self.parent_hashes = self.hash_parents()

    def run_qemu(self, tool, *args):
        completed = subprocess.run([tool, *args], cwd=self.root, capture_output=True, text=True, timeout=45)
        self.assertEqual(completed.returncode, 0, completed.stdout + completed.stderr)
        return completed.stdout

    def create(self, name, parent=None, size=None, options="compat=1.1,cluster_size=65536,refcount_bits=16"):
        args = ["create", "-f", "qcow2", "-o", options]
        if parent:
            args.extend(("-F", "qcow2", "-b", parent))
        args.append(name)
        if size is not None:
            args.append(str(size))
        return self.run_qemu(self.qemu_img, *args)

    def qio(self, name, *commands, read_only=False):
        args = ["-f", "qcow2"]
        if read_only:
            args.append("-r")
        for command in commands:
            args.extend(("-c", command))
        return self.run_qemu(self.qemu_io, *args, name)

    def check(self, name):
        self.assertIn("No errors were found", self.run_qemu(self.qemu_img, "check", "-f", "qcow2", name))

    def compare(self, name, reference):
        self.run_qemu(self.qemu_img, "compare", "-f", "qcow2", "-F", "qcow2", name, reference)

    def hash_parents(self):
        return tuple(hashlib.sha256((self.root / name).read_bytes()).hexdigest()
                     for name in ("base.qcow2", "middle.qcow2"))

    def chain(self, leaf=None):
        def backing(name, writable=False):
            backend = Backing(self.root / name, writable)
            self.addCleanup(backend.file.close)
            return backend

        chain = Chain(self.core, backing("base.qcow2"), backing("middle.qcow2"),
                      backing("leaf.qcow2", True) if leaf is None else leaf)
        return chain

    def test_real_three_layer_cross_cluster_repeat_and_reopen(self):
        self.qio("leaf.qcow2", f"write -z {CLUSTER} {CLUSTER}",
                 f"write -P 0x43 {2 * CLUSTER} {CLUSTER}", f"write -z {2 * CLUSTER} {CLUSTER}")
        shutil.copyfile(self.root / "leaf.qcow2", self.root / "expected.qcow2")
        writes = [(SECTOR, SECTOR, 0x51), (SECTOR, SECTOR, 0x52),
                  (CLUSTER - SECTOR, 2 * SECTOR, 0x53), (2 * CLUSTER + SECTOR, SECTOR, 0x54),
                  (3 * CLUSTER + SECTOR, SECTOR, 0x55),
                  (L1_SPAN - SECTOR, 2 * SECTOR, 0x56), (SIZE - SECTOR, SECTOR, 0x57),
                  (4 * CLUSTER, CLUSTER, 0x58)]
        chain = self.chain()
        self.assertEqual(chain.disk_results, [0, 0, 0])
        self.assertEqual(chain.open(), 0)
        for offset, length, pattern in writes:
            self.assertEqual(chain.write(offset, length, pattern), 0)
            self.assertEqual(chain.read(offset, length), (0, bytes([pattern]) * length))
        self.assertEqual(chain.flush(), 0)
        self.assertEqual(chain.read(0, SECTOR), (0, b"A" * SECTOR))
        self.assertEqual(chain.read(CLUSTER + SECTOR, SECTOR), (0, bytes(SECTOR)))
        self.assertEqual(chain.read(2 * CLUSTER, SECTOR), (0, bytes(SECTOR)))
        self.assertEqual(chain.read(3 * CLUSTER, SECTOR), (0, bytes(SECTOR)))
        self.assertEqual(chain.read(L1_SPAN - 2 * SECTOR, SECTOR), (0, b"E" * SECTOR))
        self.assertEqual(chain.read(L1_SPAN + SECTOR, SECTOR), (0, b"E" * SECTOR))
        reopened = self.chain()
        self.assertEqual(reopened.open(), 0)
        self.assertEqual(reopened.read(SIZE - SECTOR, SECTOR), (0, b"W" * SECTOR))
        chain.layers[-1].file.close()
        reopened.layers[-1].file.close()
        self.qio("expected.qcow2", *(f"write -P {pattern} {offset} {length}"
                                     for offset, length, pattern in writes))
        self.check("leaf.qcow2")
        self.compare("leaf.qcow2", "expected.qcow2")
        self.qio("leaf.qcow2", f"read -P 0x56 {L1_SPAN - SECTOR} {2 * SECTOR}", read_only=True)
        self.assertEqual(self.hash_parents(), self.parent_hashes)

    def test_argument_and_quota_preflight_then_reuse(self):
        leaf = self.root / "leaf.qcow2"
        original = leaf.read_bytes()
        chain = self.chain()
        cap = ((len(original) + CLUSTER - 1) // CLUSTER + 3) * CLUSTER
        self.assertNotEqual(chain.open(cap, workspace_bytes=1), 0)
        self.assertEqual(chain.open(cap), 0)
        self.assertNotEqual(chain.write(1, SECTOR, 1), 0)
        self.assertNotEqual(chain.write(0, 1, 1), 0)
        self.assertNotEqual(chain.write(SIZE - SECTOR, 2 * SECTOR, 1), 0)
        self.assertNotEqual(chain.write((1 << 64) - SECTOR, SECTOR, 1), 0)
        self.assertEqual(chain.write(SIZE, 0, 0), 0)
        self.assertEqual(chain.write(L1_SPAN - SECTOR, 2 * SECTOR, 1), FREE)
        self.assertEqual(chain.layers[-1].events, [])
        self.assertEqual(leaf.read_bytes(), original)
        for pattern in range(10):
            self.assertEqual(chain.write(0, SECTOR, pattern), 0)
        self.assertLessEqual(leaf.stat().st_size, cap)
        self.assertEqual(chain.read(0, 2 * SECTOR), (0, b"\x09" * SECTOR + b"A" * SECTOR))
        chain.layers[-1].file.close()
        self.check("leaf.qcow2")

    def test_partly_present_free_tail_cluster_is_extended_before_use(self):
        self.qio("leaf.qcow2", f"write -P 0x76 0 {CLUSTER}")
        leaf = self.root / "leaf.qcow2"
        end = leaf.stat().st_size
        self.assertEqual(end % CLUSTER, 0)
        with leaf.open("r+b") as stream:
            stream.truncate(end + SECTOR)
        self.check("leaf.qcow2")
        chain = self.chain()
        self.assertEqual(chain.open(end + CLUSTER), 0)
        self.assertEqual(chain.write(0, SECTOR, 0x74), 0)
        self.assertIn(("extend", end + CLUSTER), chain.layers[-1].events)
        self.assertEqual(chain.read(0, 2 * SECTOR), (0, b"t" * SECTOR + b"v" * SECTOR))
        chain.layers[-1].file.close()
        self.check("leaf.qcow2")

    def test_open_rejects_dirty_features_bad_refcounts_and_aliases(self):
        self.qio("leaf.qcow2", f"write -P 0x53 0 {2 * CLUSTER}")
        clean = (self.root / "leaf.qcow2").read_bytes()
        l1 = unsigned(clean, 40)
        l2 = unsigned(clean, l1) & OFFSET_MASK
        ref_table = unsigned(clean, 48)
        ref_block = unsigned(clean, ref_table)
        data = unsigned(clean, l2) & OFFSET_MASK
        bad = {
            "dirty": (72, 1, 8), "corrupt": (72, 2, 8), "extended L2": (72, 16, 8),
            "lazy refcounts": (80, 1, 8), "unknown autoclear": (88, 16, 8),
            "snapshots": (60, 1, 4), "other refcount widths": (96, 3, 4),
            "duplicate L2": (l1 + 8, l2 | COPIED, 8),
            "L2 over refcount block": (l1, ref_block | COPIED, 8),
            "missing L1 copied flag": (l1, l2, 8), "missing L2 copied flag": (l2, data, 8),
            "L2 entry aliases another": (l2 + 8, data | COPIED, 8),
            "data over L2": (l2, l2 | COPIED, 8),
            "data over header": (l2, COPIED, 8),
            "data over EOF": (l2, COPIED | ((len(clean) + CLUSTER - 1) // CLUSTER) * CLUSTER, 8),
            "compressed": (l2, 1 << 62, 8), "reserved bits": (l2, COPIED | data | 2, 8),
            "shared refcount": (ref_block + 2 * (data // CLUSTER), 2, 2),
            "missing refcount": (ref_block + 2 * (data // CLUSTER), 0, 2),
            "leak past EOF": (ref_block + 2 * ((len(clean) + CLUSTER - 1) // CLUSTER), 1, 2),
            "duplicate refcount block": (ref_table + 8, ref_block, 8),
            "unknown extension": (struct.unpack_from(">I", clean, 100)[0], 0xABCD1234, 4),
            "v2 cannot carry a dirty marker": (4, 2, 4),
        }
        for name, (offset, value, width) in bad.items():
            with self.subTest(name=name):
                corrupted = bytearray(clean)
                store(corrupted, offset, value, width)
                backend = FaultBacking(corrupted)
                chain = self.chain(backend)
                self.assertNotEqual(chain.open(), 0)
                self.assertEqual(chain.write(0, SECTOR, 1), STOPPED)
                self.assertEqual(backend.events, [])
                self.assertEqual(backend.errors, [])
        for name in ("base", "middle"):
            with self.subTest(not_a_leaf=name):
                backend = FaultBacking((self.root / f"{name}.qcow2").read_bytes())
                chain = self.chain(backend)
                chain.disks[2].parent = None if name == "base" else c.pointer(chain.disks[0])
                self.assertNotEqual(chain.open(), 0)
                self.assertEqual(backend.events, [])
        self.assertEqual(self.hash_parents(), self.parent_hashes)

    def test_refcount_block_growth_uses_self_reference_and_reopens(self):
        boundary = (CLUSTER // 2) * CLUSTER
        clean = (self.root / "leaf.qcow2").read_bytes()
        metadata = FaultBacking(clean)
        chain = self.chain(metadata)
        self.assertEqual(chain.open(), 0)
        self.assertEqual(chain.write(0, SECTOR, 0x63), 0)
        clean = bytearray(metadata.durable)
        l1 = unsigned(clean, 40)
        table = unsigned(clean, 48)
        old_block = unsigned(clean, table)
        l2 = unsigned(clean, l1) & OFFSET_MASK
        host = unsigned(clean, l2) & OFFSET_MASK
        backend = SparseBacking(clean, boundary)
        store(backend.clusters[table // CLUSTER], 0, boundary - CLUSTER)
        store(backend.clusters[old_block // CLUSTER], 2 * (old_block // CLUSTER), 0, 2)
        backend.clusters[boundary // CLUSTER - 1] = backend.clusters.pop(old_block // CLUSTER)
        end_block = backend.clusters[boundary // CLUSTER - 1]
        store(end_block, CLUSTER - 2, 1, 2)
        self.assertEqual(unsigned(backend.read(l2, 8), 0) & OFFSET_MASK, host)

        chain = self.chain(backend)
        self.assertEqual(chain.open(boundary + 2 * CLUSTER), 0)
        chain.writer.next_free = boundary // CLUSTER
        self.assertEqual(chain.write(L1_SPAN, SECTOR, 0x79), FREE)
        self.assertEqual(backend.events, [])
        self.assertEqual(chain.open(boundary + 3 * CLUSTER), 0)
        chain.writer.next_free = boundary // CLUSTER
        self.assertEqual(chain.write(L1_SPAN, SECTOR, 0x79), 0)
        self.assertEqual(backend.size, boundary + 3 * CLUSTER)
        self.assertEqual(unsigned(backend.read(table + 8, 8), 0), boundary)
        self.assertEqual(backend.read(boundary, 8), b"\0\x01\0\x01\0\x01\0\0")
        fresh = self.chain(backend)
        self.assertEqual(fresh.open(), 0)
        self.assertEqual(fresh.read(0, SECTOR), (0, b"c" * SECTOR))
        self.assertEqual(fresh.read(L1_SPAN, 2 * SECTOR), (0, b"y" * SECTOR + b"E" * SECTOR))
        self.assertNotIn(("write", host, CLUSTER), backend.events)
        target = self.root / "expanded.qcow2"
        backend.materialize(target)
        self.check("expanded.qcow2")
        self.qio("expanded.qcow2", f"read -P 0x79 {L1_SPAN} {SECTOR}", read_only=True)
        self.assertEqual(self.hash_parents(), self.parent_hashes)

    def test_reads_distinct_layers_and_rejects_parent_io_before_dirty(self):
        child = FaultBacking((self.root / "leaf.qcow2").read_bytes())
        chain = self.chain(child)
        self.assertEqual(chain.open(), 0)
        self.assertEqual(chain.read(0, SECTOR), (0, b"A" * SECTOR))
        self.assertEqual(chain.read(CLUSTER, SECTOR), (0, b"B" * SECTOR))
        self.assertEqual(chain.read(3 * CLUSTER, SECTOR), (0, bytes(SECTOR)))
        self.assertEqual(chain.read(4 * CLUSTER, SECTOR), (0, bytes(SECTOR)))
        parent_read = chain.layers[1].read

        def fail_read(offset, length):
            if length >= SECTOR:
                return b""
            return parent_read(offset, length)

        chain.layers[1].read = fail_read
        self.assertEqual(chain.write(CLUSTER, SECTOR, 1), -2)
        self.assertEqual(child.events, [])
        self.assertEqual(chain.flush(), STOPPED)
        self.assertEqual(self.hash_parents(), self.parent_hashes)

    def test_compat_v2_parents_with_a_v3_leaf(self):
        self.create("old-base.qcow2", size=SIZE, options="compat=0.10,cluster_size=65536")
        self.qio("old-base.qcow2", f"write -P 0x44 0 {CLUSTER}")
        self.create("old-middle.qcow2", "old-base.qcow2", options="compat=0.10,cluster_size=65536")
        self.create("new-leaf.qcow2", "old-middle.qcow2")
        shutil.copyfile(self.root / "new-leaf.qcow2", self.root / "expected.qcow2")
        names = ("old-base.qcow2", "old-middle.qcow2", "new-leaf.qcow2")
        before = tuple((self.root / name).read_bytes() for name in names[:2])
        layers = [Backing(self.root / name, index == 2) for index, name in enumerate(names)]
        for layer in layers:
            self.addCleanup(layer.file.close)
        chain = Chain(self.core, *layers)
        self.assertEqual(chain.disk_results, [0, 0, 0])
        self.assertEqual(chain.open(), 0)
        self.assertEqual(chain.write(SECTOR, SECTOR, 0x78), 0)
        self.assertEqual(chain.read(0, 2 * SECTOR), (0, b"D" * SECTOR + b"x" * SECTOR))
        layers[-1].file.close()
        self.qio("expected.qcow2", f"write -P 0x78 {SECTOR} {SECTOR}")
        self.check("new-leaf.qcow2")
        self.compare("new-leaf.qcow2", "expected.qcow2")
        self.assertEqual(tuple((self.root / name).read_bytes() for name in names[:2]), before)

    def test_flush_failure_stops_the_writer_without_changing_the_file(self):
        original = (self.root / "leaf.qcow2").read_bytes()
        leaf = FaultBacking(original, fail_at=1)
        chain = self.chain(leaf)
        self.assertEqual(chain.open(), 0)
        self.assertEqual(chain.flush(), -2)
        self.assertEqual(chain.flush(), STOPPED)
        self.assertEqual(chain.write(0, SECTOR, 0x72), STOPPED)
        self.assertEqual(leaf.events, [("flush",)])
        self.assertEqual(leaf.durable, original)

    def test_failure_at_every_mutating_callback(self):
        self.qio("leaf.qcow2", f"write -P 0x63 {L1_SPAN - CLUSTER} {CLUSTER}")
        old = (self.root / "leaf.qcow2").read_bytes()
        successful = FaultBacking(old)
        chain = self.chain(successful)
        self.assertEqual(chain.open(), 0)
        offset = L1_SPAN - SECTOR
        self.assertEqual(chain.write(offset, 2 * SECTOR, 0x61), 0)
        events, new = successful.events, successful.durable
        self.assertGreaterEqual(len(events), 12)
        self.assertEqual(events[:2], [("write", 79, 1), ("flush",)])
        self.assertEqual(events[-2:], [("write", 79, 1), ("flush",)])
        self.assertEqual(successful.errors, [])
        counts = {"old": 0, "dirty": 0, "new": 0}
        for fail_at in range(1, len(events) + 1):
            for persist in (False, True):
                with self.subTest(fail_at=fail_at, event=events[fail_at - 1], persist=persist):
                    cut = FaultBacking(old, fail_at, persist)
                    chain = self.chain(cut)
                    self.assertEqual(chain.open(), 0)
                    self.assertNotEqual(chain.write(offset, 2 * SECTOR, 0x61), 0)
                    self.assertEqual(cut.events, events[:fail_at])
                    self.assertEqual(chain.flush(), STOPPED)
                    self.assertEqual(chain.write(offset, SECTOR, 0x62), STOPPED)
                    self.assertEqual(chain.read(offset, SECTOR)[0], STOPPED)
                    self.assertEqual(cut.errors, [])
                    fresh = self.chain(FaultBacking(cut.durable))
                    if cut.durable[79] & 1:
                        counts["dirty"] += 1
                        self.assertNotEqual(fresh.disk_results[-1], 0)
                        self.assertNotEqual(fresh.open(), 0)
                    else:
                        self.assertIn(cut.durable, (old, new))
                        state = "old" if cut.durable == old else "new"
                        counts[state] += 1
                        self.assertEqual(fresh.open(), 0)
                        expected = b"c" * SECTOR + b"E" * SECTOR if state == "old" else b"a" * (2 * SECTOR)
                        self.assertEqual(fresh.read(offset, 2 * SECTOR), (0, expected))
        self.assertTrue(all(counts.values()), counts)
        print(f"\n  {len(events) * 2} injected write/extend/flush failures: {counts}", flush=True)
        (self.root / "recovered.qcow2").write_bytes(new)
        self.check("recovered.qcow2")
        self.qio("recovered.qcow2", f"read -P 0x61 {offset} {2 * SECTOR}", read_only=True)
        self.assertEqual(self.hash_parents(), self.parent_hashes)


if __name__ == "__main__":
    unittest.main(verbosity=2)
