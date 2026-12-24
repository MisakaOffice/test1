# Linux image boot proof of concept

`cloudos-linuximage poc` builds an isolated EFI initramfs and launches QEMU with OVMF, no network, and a new sparse file as its only disk. It does not open any workstation disks, attach existing VM images, or write to the supplied kernel, OVMF or userspace files. It is a QA runner, not an ISO helper or a Linux bundle importer/exporter.

The runner reuses the CloudOS four-partition GPT fixture. It formats only a 64 MiB extent inside the fixture's P3 as the ext4 repository. There are two 24 MiB ext4 root images with identical bytes and the same filesystem UUID. The initramfs matches the generated host partition's GPT identity, then takes the explicitly selected `alpha` or `beta` instance path. Both modes mount the selected lower image through a read-only loop device, switch into the OverlayFS merged root and run its `/sbin/init`.

| Kernel selection | OverlayFS upper/work | Expected after restart |
| --- | --- | --- |
| `qa.mode=restore` | Fresh, private tmpfs; the host repository stays read-only. | Only the lower is visible. Neither reads nor clears a saved persistent layer. |
| `qa.mode=persist` | Reuses `/host/instances/<instance>/upper` and `work` on ext4. | Sees this instance's previous persistent writes, even after intervening restore boots. |

The restore tmpfs is capped at **16 MiB** per boot (upper and work combined); `/run` has a separate 1 MiB tmpfs. These are QA marker workloads, not desktop sizing recommendations. Exhausting the tmpfs fails writes; there is no spillover to the repository or fallback to persistent mode. An unknown instance or missing/invalid boot mode is rejected before mounting the repository.

The CLI defaults to `alpha=restore`, `beta=persist` for the policy rounds. Use `--alpha-mode persist --beta-mode restore` to reverse their roles without modifying the fixture. Go callers can set `Config.InstanceModes`. These controls apply only to the two QA instances, not the product policy store or desktop UI.

The trace alternates `alpha → beta` in four rounds: seed both persistent layers; boot each instance twice under its selected policy; finally reopen both persistent layers. Restore boots must see a missing marker both times; persistent boots must see their own last persistent write. Each root reports its instance, mode, observed previous value and new value before shutdown. The final audit requires all three lower images to have the same SHA-256 as before boot, the persistent markers to match, and `e2fsck -fn` on the offline host filesystem to succeed. A final negative boot sends an unknown host PARTUUID and must shut down without entering the selected root. A failed or timed-out run leaves diagnostics but no successful receipt.

For local verification without a VM, run `go test -count=1 -v ./internal/linuximage` from `cloudos/core`. The guest branch tests use POSIX `sh` (or Git for Windows) and substitute mount/device commands; these tests do not exercise a kernel mount or prove desktop boot. Without `sh`, the shell test is skipped.

For a separate, explicitly authorized QEMU fixture run (not part of the local verification):

```text
go run ./cmd/cloudos-linuximage poc --out NEW_DIR --qemu QEMU_SYSTEM_X86_64 --firmware OVMF_CODE_4M.fd --kernel ALPINE_VIRT_KERNEL --userspace ALPINE_QA_ROOT --modules MATCHING_MODULE_DIR --boot-timeout 45s
```

Use the matching x86-64 Alpine `virt` kernel and modules from the same package build, an Alpine QA root containing `bin/busybox.static`, `sbin/mke2fs`, `sbin/e2fsck` and their musl libraries, and a firmware build compatible with QEMU EFI direct-kernel boot. The filesystem containing the output should support sparse files: `fixture.img` has 128 GB logical size, not 128 GB of fixture data. Use `result.json` and the `*.serial.log` files for evidence; do not pass `fixture.img` to the CloudOS portable-image importer.

The PoC verifies the Linux EFI stub, initramfs and Linux kernel root handoff in QEMU. It uses the generated fixture's known 512-byte canonical GPT layout; it is not a general disk discovery implementation. It does not verify Debian/Ubuntu capture or full userspace boot, a product GRUB/shim/ESP handoff, Secure Boot enforcement, bare-metal boot, P4/NTFS storage, or native integration with the CloudOS UI. A signed and trusted kernel/initramfs launch path and a real distro fixture remain release gates.

## Offline WINCACHE layout refresh

On Linux, call `linuxstore.UpgradeLayoutInitrd(ctx, p3Mount, instanceID, rootHelperPath, shutdownHelperPath)` from within `cloudos/core`. It returns `(linuxstore.Row, error)`. Use the absolute mount point of an independently verified, offline, writable P3 copy (not its `cloudos-linux` subdirectory). Run as root with exclusive access, no nested mounts, no pending boot or transaction, and enough free space for another copy of the P3 boot assets. The filesystem must support `renameat2(RENAME_EXCHANGE)` and directory fsync. Only split-pool instances are accepted. Verify the WINCACHE identity and move its disks separately; this API never opens `root.ext4`, the ESP, or a working layer.

Build trusted `./cmd/cloudos-linux-root` and `./cmd/cloudos-linux-shutdown` with `GOOS=linux GOARCH=amd64 CGO_ENABLED=0`. Pass their paths in that order. Build identity checks are not authentication: independently pin the binaries from the new layout build. Install the same pair under `usr/local/libexec` on P3 for future portable imports. Each existing slot must already have a recognized CloudOS gzip/newc tail with its matching ntfs3 module or built-in driver. The refresh preserves the distro prefix and reuses that slot's module. Sealed LAN transfers are validated, not rewritten.

The old instance is retained under `cloudos-linux/.layout-backup-<id>-<old bundleSHA256>/<id>` after the atomic exchange. A pre-existing backup is never overwritten. After an interruption, check the live and backup receipts and files before retrying; a partially prepared backup may exist if the exchange never happened. Roll back only offline, with the corresponding WINCACHE layout, by exchanging the complete verified directories, never individual files. Calling again with identical helpers leaves the live directory unchanged.

Verify with `go test -count=1 ./internal/linuximage ./internal/linuxstore` on Linux. Read back `linuxstore.Get(pool, instanceID)` with `pool` rooted at `p3Mount/cloudos-linux`; check each kernel and initrd size and SHA-256 against `Row.Members`, and `Row.BundleSHA256` against the returned row. Verify the external roots independently against the unchanged `root.ext4` members before booting.
