# Linux image boot proof of concept

`cloudos-linuximage poc` builds an isolated EFI initramfs and launches QEMU with OVMF, no network, and a new sparse file as its only disk. It does not open any workstation disks, attach existing VM images, or write to the supplied kernel, OVMF or userspace files. It is a QA runner, not an ISO helper or a Linux bundle importer/exporter.

The runner reuses the CloudOS four-partition GPT fixture. It formats only a 64 MiB extent inside the fixture's P3 as the ext4 repository. There are two 24 MiB ext4 root images with identical bytes and the same filesystem UUID. The initramfs matches the generated host partition's GPT identity, then takes the explicitly selected `alpha` or `beta` instance path. It uses a read-only loop device for the lower image, and that instance's directories on the host ext4 filesystem as OverlayFS upper/work. It switches into the merged root and runs the root image's `/sbin/init`.

The trace is `alpha → beta → alpha → beta`. Both first boots must see a missing marker, both second boots must see their own earlier value, and all four must write their assigned value and shut down. The final audit requires all three lower images to have the same SHA-256 as before boot, the upper markers to have the expected values, and `e2fsck -fn` on the offline host filesystem to succeed. A final negative boot sends an unknown host PARTUUID and must shut down without entering the selected root. A failed or timed-out run leaves diagnostics but no successful receipt.

Run from `guestool`:

```text
go run ./cmd/cloudos-linuximage poc --out NEW_DIR --qemu QEMU_SYSTEM_X86_64 --firmware OVMF_CODE_4M.fd --kernel ALPINE_VIRT_KERNEL --userspace ALPINE_QA_ROOT --modules MATCHING_MODULE_DIR --boot-timeout 45s
```

Use the matching x86-64 Alpine `virt` kernel and modules from the same package build, an Alpine QA root containing `bin/busybox.static`, `sbin/mke2fs`, `sbin/e2fsck` and their musl libraries, and a firmware build compatible with QEMU EFI direct-kernel boot. The filesystem containing the output should support sparse files: `fixture.img` has 128 GB logical size, not 128 GB of fixture data. Use `result.json` and the `*.serial.log` files for evidence; do not pass `fixture.img` to the CloudOS portable-image importer.

The PoC verifies the Linux EFI stub, initramfs and Linux kernel root handoff in QEMU. It uses the generated fixture's known 512-byte canonical GPT layout; it is not a general disk discovery implementation. It does not verify Debian/Ubuntu capture or full userspace boot, a product GRUB/shim/ESP handoff, Secure Boot enforcement, bare-metal boot, P4/NTFS storage, or native integration with the CloudOS UI. A signed and trusted kernel/initramfs launch path and a real distro fixture remain release gates.
