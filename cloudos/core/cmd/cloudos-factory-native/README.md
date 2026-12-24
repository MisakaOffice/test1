# CloudOS factory-native

Install the Linux amd64 executable as `/usr/local/libexec/cloudos-factory-native`, owned by root and mode `0755` (not setuid). Replace the installed file atomically when upgrading. Run the disk operations as root with exactly one argument. Reserve `seal` for offline administrator maintenance; do not delegate it via the GUI, runtime, or sudoers. No environment variable or CLI option can override the enrollment or skip a safety check. The backend does not reboot.

| Command | Successful result (`stdout`, one JSON object) |
| --- | --- |
| `protocol` | `{"handoffSchemaVersion":2,"handoffVerification":"sealed-metadata"}`. CLI-only capability discovery, without reading enrollment or entering any disk or firmware workflow. |
| `status` | Schema 1, `verification: "identity"`, `systemId`, `name`, exact `windowsBoot`, `cacheBusy`, and optional existing `bootNext`. Checks the protected P3 seal and enrollment binding only; no mounts, image scans or firmware writes. This is not a boot-readiness verdict. |
| `keep-v2` (`keep` for direct administration) | Schema 2, `mode: "keep"`, `verification: "sealed-metadata"`, `sealGeneration` (64 lowercase hexadecimal characters), and exact `bootNext` confirmed after detach. No working-child write or template content read. |
| `restore-v2` (`restore` for direct administration) | Same schema and seal verification with `mode: "restore"`, confirmed `bootNext`, and `recovery` (the old child filename in `CloudOS/Boot`). |
| `seal` | Administrator-only deep verification and publication to P3, with the resulting `sealGeneration`. Never replaces the child or schedules `BootNext`. |

Errors are nonzero and use stderr. Do not reboot on failure, in particular if firmware readback failed after a write. Do not blindly retry a restore with a pending intent.

## Incremental baselines

An administrator explicitly runs `baseline-init` as root on an already sealed, installed CloudOS system. It authenticates V0 against the enrollment and seal without moving or adopting the legacy active writable disk as a published image. Do not delegate migration to the kiosk or grant it direct helper access. After migration the presence of either the protected catalog or `baseline-catalog.key` blocks legacy `keep`, `restore` and `seal` under the same lock. A catalog without its key, a key without a catalog, a corrupt catalog, and an outstanding transaction all require offline maintenance; do not remove markers or rerun migration to bypass them.

The separate `baseline-*` verbs return one schema-3 object containing `schemaVersion`, `systemId`, `action` (the exact literal verb), `version` (selected `Vn`), `draft` (boolean), `previous` (selected version’s parent or `""`), and `verification`. Only the three boot commands return `bootNext`, after the P4 checks and confirmed P3 commit. The v2 `protocol` probe is unchanged.

| Command | Successful action and verification |
| --- | --- |
| `baseline-status` | Read the authenticated catalog, not boot readiness (`authenticated-catalog`); absence of the catalog and key is an error. |
| `baseline-boot-status` | Read the same authenticated slot, revision, release ID and draft state before a desktop start without mounting WINCACHE for storage statistics or compaction estimates. Requires a matching runtime and helper. The following boot command still validates the disk, chain, ESP and firmware. |
| `baseline-start` | Boot a fresh child of the selected baseline; park any active draft (`sealed-metadata`). |
| `baseline-update` / `baseline-resume` | Create a fresh draft or boot the exact registered draft (`sealed-metadata`). |
| `baseline-publish` | Verify the exact draft offline, freeze it as `version-N.vhdx`, and verify its new `blank-N.vhdx` before selecting it (`offline-chain`). |
| `baseline-discard` / `baseline-rollback` | Retire the registered draft without publishing, or select the previous published parent without deleting version history (`sealed-metadata`). |
| `baseline-init` | Explicitly enroll the original sealed files as V0 (`offline-chain`). |
| `baseline-repair` | When WINCACHE only needs one Windows boot to replay its NTFS journal (`$LogFile` 2.0, restart needing recovery, or dirty flag), write the `CloudOSBootIntent` UEFI variable and `BootNext` for the current active slot so Windows replays the journal and reboots back into CloudOS (`repair-handoff`); does not touch P4, the catalog, or any VHDX. A clean WINCACHE or any other failure is an error. |

The helper requires protected offline mount and NTFS evidence, reserves space for native Windows growth and prior files, and refuses unsupported chain depth or registry hives. Publication checks known Windows servicing markers; it cannot prove that arbitrary third-party installers finished or that Windows will successfully boot the new chain. There is no automatic replay of an unresolved P3 intent: preserve the identified disks and inspect them offline. Do not deploy migrated systems before qualifying multilevel native boot, NTFS ACL readback, durability after interruption, and capacity on the actual target.

## Enrollment and prerequisites

`/etc/tci/factory-native.json` is a single-link, root-owned mode `0600` or `0400` file under root-owned, non-symlink directories. Exactly these fields are required; fill them from the factory's actual sealed copy and target system, not the example values:

```json
{
  "schemaVersion": 1,
  "systemId": "win10-ltsc",
  "name": "Windows 10 LTSC",
  "machineUuid": "<DMI product UUID>",
  "diskGuid": "<GPT disk GUID>",
  "espPartUuid": "<P1 PARTUUID>",
  "cachePartUuid": "<P4 PARTUUID>",
  "baseSha256": "<full sealed base.vhdx SHA-256>",
  "blankSha256": "<full sealed blank.vhdx SHA-256>"
}
```

- Use one fixed physical disk with GPT P1 ESP, P2 MSR, P3 `CLOUDOS` ext4, and P4 `WINCACHE` NTFS. Sealing and sealed handoff require the installed P3 to be the running ext4 root; a Live overlay is insufficient. Idle loop/NBD slots do not count as extra disks. An unrelated active block device is refused.
- The firmware must already have exactly one active Windows Boot Manager for the enrolled ESP (matching GPT signature, number, start, length and exact loader path). CloudOS must be first in `BootOrder`; installed CloudOS must also be `BootCurrent`. The backend never creates a boot entry or changes `BootOrder`. Before the operation, `BootNext` must be absent. Keep Secure Boot and normal firmware verification enabled if configured for this installation.
- Provide the factory BCD on P1: the sole default Windows loader's `device` and `osdevice` must bind to the enrolled P4 and `\CloudOS\Boot\active.vhdx`. The backend parses the offline hive and PE headers; it does not replay BCD logs or substitute for signature verification. `base.vhdx`, `active.vhdx` and `blank.vhdx` are distinct regular files in `CloudOS/Boot`, with a fixed independent base and same-directory differencing children. The base/active Windows partition must have the same GPT and NTFS identity.
- P4 must not be mounted, held or used as swap. Provision a factory deployment without an automatic P4 mount, or cleanly unmount it before invoking the backend; it will not unmount a mount it did not create. Have `efivarfs`, FUSE, an idle Linux NBD slot (or `modprobe nbd`), `blkid` and the trusted distribution `ntfs-3g` tools. Finish Windows with a full shutdown, not Fast Startup or hibernation.
- In Windows maintenance, set a protected, non-null DACL on **P4 root**, `CloudOS`, `CloudOS/Boot`, `base.vhdx`, and `blank.vhdx`. The owner must be `SYSTEM` or `BUILTIN\Administrators`. Permit only read/traverse-style rights to other SIDs; broad write/modify, ownership and ACL changes, delete, and directory `DELETE_CHILD` grants are rejected. Use standard allow/deny ACEs. The helper reads actual `system.ntfs_acl` descriptors with `ntfs-3g`, not DOS read-only or Linux mode as a proxy. `active.vhdx` is separate, excluded from the seal, and must remain writable for native Windows boot.
- Run `seal` from installed CloudOS after a full Windows shutdown and any ACL or baseline update. It compares full SHA-256 of base and blank against the pre-existing trusted registration, deeply checks ESP/BCD and NTFS/VHDX, and publishes a root-only `0600` seal in `/var/lib/cloudos-factory-native`. Maintenance invalidates the previous seal before the deep cache checks. Absent, obsolete, corrupt, incompatible, or unverifiable seals require explicit maintenance; there is no slow fallback.
- At click time the helper compares offline MFT references and sequence numbers (`ntfsinfo -t -F`), immutable timestamps and size, Windows descriptor hashes, VHDX envelope and BAT metadata, and live effective active NTFS identity. It never rehashes the base or scans the base NTFS independently. An effective active read can still reach parent blocks. Restore verifies the small staged and installed child and repeats metadata checks on the RW remount. Metadata matching cannot detect all offline payload edits or silent corruption. Provision with no other privileged disk writers or automounters on this disk.

## NTFS safety policy

The [ntfs-3g 2022.10.3 `layout.h`](https://github.com/tuxera/ntfs-3g/blob/2022.10.3/include/ntfs-3g/layout.h) defines `VOLUME_IS_DIRTY = 0x0001`, `VOLUME_FLAGS_MASK = 0xc03f`; `0x0080` is **outside** that mask, not a documented clean bit. [`volume.c`](https://github.com/tuxera/ntfs-3g/blob/2022.10.3/libntfs-3g/volume.c) reads the flags unmasked and separately checks hibernation and the transaction log for RW. The backend never writes or masks volume flags. A sole `0x0080` is considered only for the enrolled DMI/GPT P4 `WINCACHE`, NTFS 3.1, with the audited `2022.10.3` tool banners, `ntfs-3g.probe --readonly`, independently read hibernation and journal state, and a verified child chain and sealed hashes. Verify package provenance from the distribution; printing a version is not package attestation. The [ntfsls version command](https://github.com/tuxera/ntfs-3g/blob/2022.10.3/ntfsprogs/ntfsls.c) returns 1 after a valid version banner. This exception is confined to that exact diagnostic call, not NTFS evidence commands. The inner volume requires flags `0x0000`. P4 mounts use `norecover`, never `force` or `remove_hiberfile`.

The restart-page layouts, update sequence and clean flags follow [`logfile.h`](https://github.com/tuxera/ntfs-3g/blob/2022.10.3/include/ntfs-3g/logfile.h) and [`logfile.c`](https://github.com/tuxera/ntfs-3g/blob/2022.10.3/libntfs-3g/logfile.c). Accept validated `RSTR` 1.1 with a clean latest restart, or a wholly `0xff` log (verify the reported full length and EOF). Boot checks stop for maintenance if an all-FF prefix would require reading a journal larger than 8 MiB. A successful seal does not waive this live check. Refuse 2.0 because `ntfs_volume_check_logfile` treats it as potentially cached Windows metadata, and refuse other unknown formats, torn pages, dirty flags and active/unknown hibernation headers. A successful read-only probe is not itself a clean-shutdown check.

## Restore durability and acceptance

Restore persists an intent, verifies a same-directory staged copy, creates and syncs a non-overwriting hard link to the original NTFS file, then performs the replacement rename and verifies the active bytes and both file identities. See [`ntfs_fuse_safe_rename`](https://github.com/tuxera/ntfs-3g/blob/2022.10.3/src/ntfs-3g.c): this driver implements overwrite rename with multiple NTFS operations. This is a staged, recoverable replacement behind an isolated mount, **not** a guarantee that `active.vhdx` always exists through sudden power loss. A present `.cloudos-factory-restore.pending` blocks both modes; inspect the referenced names offline, preserve the original, and recover manually before clearing the intent. A confirmed clean unmount and unaltered outer volume flags are required before BootNext. Backups are never automatically deleted.

Build from `cloudos/core` with `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags='-s -w' -o cmd/cloudos-factory-native/cloudos-factory-native-linux-amd64-freeze ./cmd/cloudos-factory-native`. Install under the unversioned executable name above. The generated binary is ignored by Git.

For host-only verification run `go test ./cmd/cloudos-factory-native ./internal/factorynative`. Additional offline evidence for parser checking: full EFI `Boot####` identity/path listing, a read-only exported `BCD` (not a mounted image), and each inner/outer two-page restart prefix with full `$LogFile` length, `ntfsinfo --mft` flags/version, `ntfs-3g.probe --readonly` result, and hibernation-file evidence. On the target, run `status` first, verify clean `keep`/`restore`, check unmounts and exact `BootNext`, then independently validate the resulting Windows boots. A parser test or successful build is not a boot acceptance result.
