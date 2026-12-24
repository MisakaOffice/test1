# Native system VHDX cache

`Manager.Root` is the **existing** `P4/CloudOS` directory, not the partition root.
The caller validates the registered, clean, local NTFS mount and holds the shared
cross-process cache lease around the entire higher-level operation. The lease
must also cover any subsequent boot handoff. The manager then takes its own
non-blocking file lock in `Boot` (shared for reads, exclusive for writes); it
never acquires the caller's lease. On contention, retry `ErrBusy` from the caller.
The package does not mount devices, write raw disks, use BCD, or inspect or
account for files in `UserData`.

## Integration

| Method | Contract |
| --- | --- |
| `CurrentSelection(ctx) (*Selection, error)` | Bounded read of the active selection manifest (4 KiB maximum); never opens images. `nil` means no recorded selection. For discovery/default-version resolution only. |
| `Status(ctx, selection) (Status, error)` | Metadata checks (including the small working allocation table); no image payload hashing. `Selection` is the query, `Current` is the recorded active selection, and `Cached`, `Prepared`, and `Active` describe the query. A zero selection queries the active slot. |
| `Verify(ctx, selection) (Status, error)` | Read-only full base SHA-256 and allocation/linkage checks, including the selected working child and pristine blank if present. Require `Active && Verified` before using the result for a boot attempt. This is not a Windows shutdown or bootability test. |
| `Prepare(ctx, selection, sourcePath) (Status, error)` | Import a missing immutable base, prepare a blank and working child if needed, and select it. An existing cached base is verified and never replaced, even if a different source is supplied or the original source is offline. |
| `Select(ctx, selection) (Status, error)` | Select a cached version/role without an import source. Reuse a parked working child, or derive one for an unused role. |
| `Reset(ctx, selection) (Status, error)` | Only the exact active selection may be reset. Install a fresh working child and return the location of the retained former child in `RecoveryPath`. |
| `CaptureDesktop(ctx, selection, output) error` | Copy and sync only the exact active child, byte for byte, into a caller-owned empty regular file. The caller owns publication and cleanup. |
| `CaptureDesktopWithOptions(ctx, selection, output, options) error` | Same capture, with optional byte progress and a repository space check before copying and after syncing the output. Progress completion is not publication. |
| `RestoreDesktop(ctx, selection, input, expectedSHA) error` | Verify the authorized child against its lowercase SHA-256 and the currently active selection's cached base. Install different bytes atomically, retaining the old child. Matching bytes are a verified no-op. |
| `Recover(ctx) (Status, error)` | Complete a valid interrupted transaction, or fail closed if its recorded identities do not match. Same offline/lease preconditions as other writes. |
| `Budget(ctx) (Budget, error)` | Report actual filesystem bytes free, the two configured reserves, the active child's estimated remaining growth, and uncommitted `AvailableBytes`. No image payload hashing. |

`Selection.BaseKey()` is the lowercase SHA-256 of the exact bytes of `SystemID`,
a NUL delimiter, and `Version`; all roles share it. Pass `Status.BaseKey` to the
WinPE `--base-version` option. The only standalone parent (fixed or dynamic
VHDX) is the real, single-link file `\CloudOS\Boot\base-<base-key>.vhdx`;
`Bases/<base-key>/base.json` is only its digest and identity manifest. The only
boot slot is `\CloudOS\Boot\active.vhdx`.
Active, blank, parked and recovery children all require the exact relative
locator `.\base-<base-key>.vhdx` and the matching `parent_linkage`; there are no
alternate or cross-directory locators. The package never prunes parked or
recovery files. Repeated resets retain backups and can eventually exhaust capacity.

The previous `Bases/<base-key>/base.vhdx` layout is not upgraded in place. An
unmarked existing cache or a recognized legacy manifest/locator is rejected with
`ErrLegacyLayout`. Keep the old parent and children together, make an offline
backup, and migrate with a separately verified process. Do not move the old
parent, copy it to an alias, or edit a locator in place; this manager does not
perform the migration or replace an unregistered `active.vhdx`.

`Manager.ReserveBytes == 0` selects `DefaultReserveBytes` (16 GiB) for paging and
safety. `Manager.OtherReservedBytes` is the caller's commitment for *remaining*
growth of personal disks and any other promises not already reflected in free
space. `AvailableBytes` is `FreeBytes` minus those reserves and
`ActiveGrowthBytes`, floored at zero. `ShortfallBytes` is nonzero if the reserves
do not fit. Inactive children do not have a growth reservation until selected. There is
no implicit quota or eviction policy. To reserve for a first cache before one
exists, main must add its chosen default system-cache allowance separately.

Keep discovery and GUI refresh on `CurrentSelection` and `Status`. Just before
scheduling boot, run `Verify` once for the final selection while still holding
the outer lease. A successful `Prepare`, `Select`, `Reset`, or `Recover` yields a
full verification for the same verified result; the caller can reuse that result
within the same leased operation. SHA-256 results are reused for the same base
within one call only, not persisted across independently leased boot attempts.

## Safety and recovery

Provide a stable, trusted, local import directory or hold the repository's read
lease for the source and all its parents. QCOW2 backing paths must be confined to
the source file's directory tree, relative, and resolve to same-size QCOW2 regular
files. Symlinks, external data files, dirty or encrypted headers, and internal
snapshots are rejected. Files are checked before `qemu-img` is allowed to open
the chain; `qemu-img check` runs without repair, and conversion uses explicit
input/output formats and `subformat=dynamic` with 2 MiB blocks
(`block_state_zero=off`), so all-zero blocks stay absent and read as zero. The
result is fully allocated on the host filesystem, checked for standalone
geometry (payload blocks may only be NotPresent, Zero or FullyPresent), sealed
with SHA-256, and not edited in place. File and directory confinement assume
cooperating readers and writers; this is not a sandbox for a hostile process
with write access to the source repository or cache.

Linux stages imports in `Boot` and syncs a separate import journal before renaming
the sealed parent into place and committing its manifest. Recovery checks the
parent digest before finishing the import; it does not activate the imported
version or touch the previous active child. A subsequent `Prepare` or `Select`
can select it without the original source. For an active-slot change, Linux
commits file data and directory changes in order: synced journal, hard link
to preserve the former child, atomic replacement of `active.vhdx`, synced
selection manifest, then journal removal. Only the former working child is linked,
transiently; the parent is never linked. Read APIs return `ErrRecoveryPending`
without writing when a journal exists. Once main confirms the workspace is
offline, `Recover` resumes that transaction. Do not guess or delete the journal
if recovery fails. Windows
support exercises file-only operations; power-loss durability is specified for
the Linux path and depends on the mounted filesystem honoring file and directory
syncs.

Desktop checkpoints contain only `active.vhdx` bytes, not the immutable parent,
selection metadata, or personal storage. The caller owns checkpoint authorization,
selection/role binding, offline proof, and repository reserves. Supply an open,
named, single-link regular file outside `Boot`, `Bases`, and `UserData`; capture
needs an empty writable file, and restore needs an immutable readable file.
Neither method closes the supplied file or changes its seek offset. The manager
checks the full cached base digest, VHDX structure, and available copy space; it
bounds the host file length by fully allocated child geometry plus padding.

Both methods return `ErrRecoveryPending` instead of starting over when a journal
is already pending. Under the offline lease, call `Recover` to finish a valid
restore without reopening the checkpoint, then retry if needed. Restore recovery
checks the SHA-256 of the staged or installed child and the old child: VHDX write
GUIDs alone do not distinguish copies. Recovery returns the preserved path in
`RecoveryPath`. An orphan `.restore.vhdx` without a journal or inconsistent state
requires offline investigation; the manager leaves that state intact.

A clean VHDX log cannot prove a clean Windows shutdown. Disable hibernation and
Fast Startup in Windows (`powercfg /hibernate off`), then use a full shutdown
(`shutdown.exe /s /t 0`, not `/hybrid`). Before mutation after a Windows session,
main should require a fresh offline proof tied to the exact active child and
registered P4: confirm the outer NTFS is clean and idle; in WinPE use the supported
Windows VHDX stack to inspect the active logical Windows partition read-only,
confirm its NTFS is clean and `hiberfil.sys` is absent. Fail closed if that cannot
be verified. `qemu-img` is used for the standalone base, not for mounting or
proving the Windows differencing child bootable.
