# Debian x86-64 desktop QA fixture

Build source: Debian 13.8.0 amd64 LXDE live ISO. The installer checks the signed `SHA512SUMS` against the pinned Debian CD key `DF9B9C49EAA9298432589D76DA87E80D6294BE9B`, then hashes the entire ISO. The build runs offline inside disposable QEMU, not on a development VM. It expands the distribution filesystem with its Linux metadata, enables a lightdm/Openbox session and creates only the locked, non-sudo test account `desktop`. The build procedure is reproducible; filesystem UUIDs and timestamps are not bit-reproducible.

From the repository root, use Python 3.11+, curl, GnuPG, 7-Zip, QEMU with qemu-img, and 24 GiB or more free on an independent build volume:

```powershell
python -B cloudos/tests/linuxdesktop/debian/build.py --output .tmp/linux-desktops/debian --qemu (Resolve-Path .tmp/layerboot-tools/qemu-2025/qemu-system-x86_64.exe).Path --sevenzip (Resolve-Path .tmp/layerboot-tools/7zip/7z.exe).Path --gpg 'C:/Program Files/Git/usr/bin/gpg.exe'
```

Use a fresh output directory; the builder refuses to overwrite published files. `--iso-url` may point to another Debian mirror: verification is identical. A cached ISO, `SHA512SUMS`, `SHA512SUMS.sign` and untrusted signing key `role.asc` under `work/` are reverified. The ISO, extracted squashfs and build overlay are not product inputs. `--resume` accepts only a completed staging build and re-runs acceptance. Do not run multiple builds in the same directory.

## Boot contract

- `root.ext4`: raw, unpartitioned ext4 filesystem starting at byte zero, label `DEBIAN-DESKTOP`. No ESP, GRUB, VM state, user-provided files or SSH keys are imported. The empty fstab lets either an initramfs-supplied overlay root or a direct ext4 root stand.
- `kernel` is the ISO's x86 bzImage; `initrd` contains the matching original Debian initramfs-tools/live-boot archive (early newc archives followed by zstd-compressed newc), plus one appended gzip/newc entry. This entry preserves Debian's `/init` and adds a runtime mask for `serial-getty@ttyS0` before moving `/run`. This keeps agetty's tty hangup from interrupting graphical proof. For `boot=cloudos`, append the external newc archive with `scripts/cloudos` plus the root helper, aligned to four bytes. The delivered initrd is not itself a CloudOS dispatcher.
- Standalone QEMU: attach the disk via virtio-blk and provide an emulated display (`-vga std` works, including with `-display none`). Append `root=/dev/vda rootfstype=ext4 rw rootwait console=tty0 console=ttyS0,115200n8 cloudos.instance=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa cloudos.mode=persist cloudos.desktop-proof=1`. On Q35 SATA use `/dev/sda` instead. The standalone opt-in is **not** required by CloudOS.
- With the outer CloudOS hook, keep the real GRUB arguments: `boot=cloudos root=cloudos cloudos.host=<pool-PARTUUID> cloudos.instance=<32-hex> cloudos.slot=<slot> cloudos.mode=<restore|persist> console=ttyS0,115200 console=tty0 ro`. The hook supplies `/run/cloudos-instance`.
- Each boot reports distribution, instance, mode and boot ID to ttyS0. The probe queries the actual X server as `desktop`, checks the Openbox EWMH property and visible test window, then reports the session UID, Xorg/WM processes and X dimensions. It does not grant the session user access to serial or privilege to shut down.
- On `/run/cloudos-instance` (or standalone opt-in), the root-owned service atomically records the current boot ID under `/var/lib/cloudos-desktop-qa/<instance>`. `PREVIOUS_MARKER=none` means no previous write; `CURRENT_MARKER` identifies this boot. A subsequent persist boot should return the previous boot ID; a fresh restore boot should not. `GRAPHICAL_SESSION_OK` precedes a five-second screenshot window and normal systemd poweroff.
- The acceptance runner shares one private qcow2 overlay across two cold boots (virtio then AHCI), checks both poweroffs and the previous/current marker chain; no acceptance write enters the delivered base. `evidence/build.log` records real initramfs module loads, util-linux versions and fsck. `boot1.log`, `boot2.log`, `signature.txt` and `manifest.json` are also under `evidence/`.

## Final offline pool and root checks (Windows)

After the hypervisor has **shut down** the trial and released its disks, from the repository root:

```powershell
python -B cloudos/tests/linuxdesktop/debian/offline_fsck.py .tmp/linux-desktops/<stopped-trial> > final-fsck.log
if ($LASTEXITCODE -ne 0) { throw 'Offline ext4 audit failed; inspect final-fsck.log' }
```

The runner refuses VMware locks and holds a Windows read handle denying writers and deletion for the whole inspection. It starts a separate, networkless Debian checker, **never the target OS**. Both file and raw block nodes are read-only. The checker validates partition 2's PARTUUID and ext4 UUID against `ids.json`, runs `e2fsck -fn` on the unmounted pool, then mounts it `ro,noload` and checks each `cloudos-linux/<instance>/v*/root.ext4` via a read-only loop. Both known v0 roots are required; additional slots are checked. A zero fsck exit alone is not enough: the on-disk state must be `clean` with no `needs_recovery` flag. See `FSCK_CLEAN` for per-filesystem counts and `QA_FSCK_COMPLETE` for overall success. There are no repairs, journal replays, host mounts or image copies. Temporary checker files live in `--desktop`, not the trial. Run the separate `audit_pool.py` to compare content digests; clean metadata does not prove immutable contents.

`python -B cloudos/tests/linuxdesktop/debian/test_offline_fsck.py -v` builds only disposable 96 MiB GPT fixtures, exercises real `e2fsck`, and compares each entire raw disk's SHA-256 before and after the check. It does not look up or require an acceptance trial.
