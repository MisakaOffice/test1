# Offline QCOW2 layer store

`Run` operates on an existing `<SystemsDir>/<SystemID>` directory. It does not import or register systems. `image.qcow2` is the standalone L0 and is never rewritten by this package. All QCOW2 files are siblings; the image passed to handoff is a basename, not a path. The store requires ordinary uncompressed QCOW2 v2/v3 without external data, encryption, internal snapshots, or persistent bitmaps.

| Operation | Result |
| --- | --- |
| `list` | Returns versions in publication order and the default version when none was requested. Does not initialize the store. `Image` is empty. |
| `inspect` | Checks the selected active L2, its L1 and L0 without writing or creating files. `Image` is empty when that role has not been prepared. |
| `prepare` | Lazily creates L1 for `initial`, and a clean active and restore L2 for the selected role when absent. Existing activity is preserved. |
| `reset` | Atomically replaces only the selected active L2 with an empty overlay on its checked L1. A missing restore overlay can be regenerated; existing restore data and other selections are not changed. |
| `publish` | Requires a prepared admin L2. Safely rebases a temporary copy onto L0, then installs it as the new L1. Checks and creates a clean admin L2 pair for the new version. No old version or user activity is committed or replaced. |

Roles are `guest` (default), `user`, and `admin`. The first version is always `initial`; a successful publish makes its new version the default. Simple releases use `v-<version>.qcow2`, `r-<version>-<role>.qcow2`, and `r-<version>-<role>.restore.qcow2`. Long release IDs use a SHA-256 stem so basenames fit the firmware handoff. The metadata `.layerstore.json` is the authoritative record of published versions, not a directory scan of QCOW2 files.

## Offline access and concurrency

Use a local filesystem that supports the native lock and same-directory rename. Keep the system directory and L0 stable and writable by the managing account only. No external process, firmware, mount, importer, or virtual machine may modify the repository or use its images during a store write. The locks only coordinate callers using this package; they cannot enforce the offline requirement against other software.

Linux and the supported Unix hosts use `flock` on the existing system directory. Windows uses `LockFileEx` past the logical end of the existing immutable L0 so the lock does not modify its contents or block QEMU reads of actual disk data. Readers share the lock; writes need it exclusively. Contention across processes returns `ErrBusy`; separate systems have separate locks. There is no lock file to clean up after exit or a crash. Read-only operations never create a file, write an image, or update catalog data.

## Failure and recovery

Writes use staged sibling files. `qemu-img` opens no writable path to a source or parent. New files are checked and synced before rename. Ordinary errors and cancellation before the commit point remove staged files and newly installed files. Reset replaces the active file in one rename after all other checks. Publish replaces the catalog as its last rename, so an unlisted destination is never selected by readers; an existing destination image is not overwritten. Cleanup errors are reported separately or joined with the operation error.

Process exit releases the OS lock even on abrupt termination, but rollback code cannot run after a kill or power loss. This is not a power-loss journal and does not promise directory-entry durability across a storage failure. A kill may leave `.layerstore-tmp-*` files or final names for a release whose catalog update did not commit. A conflicting retry fails closed. With all consumers stopped, back up the directory and compare the catalog and exact backing chains before moving aside only verified staging/orphan files. Do not delete or rename `image.qcow2` or any file needed by a catalogued version. If the catalog survived but its chain did not, repair from a known-good backup; do not assume an older chain is selected automatically.

## Verification

From the `cloudos/core` module, run `go test ./internal/layerstore -count=1`. For the real lifecycle test, place `qemu-img` and `qemu-io` on `PATH` and run `go test ./internal/layerstore -run TestRealQEMUOfflineLifecycle -count=1 -v`. All test images are created under Go temporary directories.
