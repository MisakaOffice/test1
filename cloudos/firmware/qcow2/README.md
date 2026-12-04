# CloudOS read-only qcow2 reader

This freestanding C11 reader implements a subset of the public
[qcow2 format specification](https://www.qemu.org/docs/master/interop/qcow2.html).
Link `qcow2.c` and include `qcow2.h`. The reader does not open files, allocate
memory, write the image, or call a C runtime.

## Firmware contract

- Call `cq_open` with a caller-owned `cq_disk`, physical file size in bytes,
  and a `cq_read_at` callback. The callback must fill the entire request on
  success and may receive unaligned on-disk byte offsets and small lengths.
  Both APIs and the callback return `0` for success, nonzero for failure.
- On success, `virtual_size` is the guest size in bytes, `backing_name` is
  NUL-terminated (empty for a base image), and `parent` is `NULL`. After opening
  each named file in the same directory, link the layers via `child.parent`.
  Do not construct `cq_disk` by assigning its internal fields. The adapter
  must check filename/file identity (including FAT case folding) and must keep
  the objects and backing files valid and unchanged for the lifetime of reads.
- `cq_read` accepts arbitrary byte ranges within `virtual_size` and needs the
  complete explicit parent chain, including for reads that hit child data.
  No image may appear twice, and `CQ_MAX_CHAIN_DEPTH` (8) counts the active
  layer and all parents. A missing or unexpected link, pointer cycle, or
  longer chain fails. Discard the entire output buffer if any read fails;
  earlier chunks may already be filled.

## Supported subset

- Clean v2/v3 images using standard L2 entries, 512 B–2 MiB clusters, and the
  active L1 table. Allocated data is read in cluster-bounded chunks; L1/L2
  holes fall through to the parent and zero-fill where there is no parent data.
  v3 explicit zero clusters never fall through, including preallocated zeros.
- The backing format extension must be exactly `qcow2` if it is present. If
  omitted, the supplied parent must still be opened as qcow2. Backing names
  use at most 255 ASCII letters, digits, dots, underscores, or hyphens and
  cannot end in a dot. Paths, raw backing files, and automatic resolution
  are not supported.
- Rejects dirty or corrupt headers, incompatible features (including extended
  L2 and external data), encryption, internal snapshots, bitmap metadata,
  and any accessed compressed cluster. Unknown compatible and auto-clear
  features that may be ignored by a reader are not interpreted.
- Checks header/table extents and validates mappings and reference counts
  reached by a read. It does not scan unused entries or perform a complete
  image consistency check at open. A successful open is not a guarantee that
  all later reads will succeed. There is no metadata cache.

## Verification

Run the self-contained host fixtures from this directory (use `zig cc` instead
of `cc` and an `.exe` output suffix on Windows):

```sh
mkdir -p .build
cc -std=c11 -Wall -Wextra -Werror -I. qcow2.c tests/test_qcow2.c -o .build/test-qcow2
.build/test-qcow2
```

To verify x86-64 UEFI linkability without a CRT or SDK (Zig 0.14.1):

```sh
zig cc -target x86_64-uefi -std=c11 -Os -ffreestanding -fno-stack-protector -mno-red-zone -nostdlib -c qcow2.c -o .build/qcow2.obj
zig cc -target x86_64-uefi -std=c11 -Os -ffreestanding -fno-stack-protector -mno-red-zone -nostdlib -I. -c tests/link_uefi.c -o .build/link_uefi.obj
zig lld-link /nodefaultlib /machine:x64 /subsystem:efi_application /entry:efi_main /out:.build/qcow2-link-test.efi .build/link_uefi.obj .build/qcow2.obj
```

The link probe is not a boot application or a replacement for the UEFI adapter.

For an optional format interoperability test, generate and read a disposable
v2/v3 parent/child pair. `qemu-img` and `qemu-io` are fixture tools only, not
firmware dependencies. Run these commands from this directory; `mktemp`
creates a fresh fixture directory under `.build`.

```sh
cc -std=c11 -Wall -Wextra -Werror -I. qcow2.c tests/read_generated_chain.c -o .build/read_generated_chain
fixtures=$(mktemp -d .build/fixtures.XXXXXX)
(
    set -e
    cd "$fixtures"
    qemu-img create -f qcow2 -o compat=0.10,cluster_size=65536 base.qcow2 256K
    qemu-io -f qcow2 -c 'write -P 0x41 0 0x40000' base.qcow2
    qemu-img create -f qcow2 -F qcow2 -b base.qcow2 -o compat=1.1,cluster_size=65536 child.qcow2
    qemu-io -f qcow2 -c 'write -z 0x10000 0x10000' -c 'write -P 0x62 0x20000 0x10000' child.qcow2
    ../read_generated_chain base.qcow2 child.qcow2
)
```
