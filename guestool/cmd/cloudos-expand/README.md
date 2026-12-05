# CloudOS storage expansion

## Rehearse on a disposable raw image

```sh
cloudos-expand rehearse --source /var/tmp/source.raw --workspace /var/tmp/expand-01 --add-gib 8
cloudos-expand rehearse --source /var/tmp/source.raw --workspace /var/tmp/expand-02 --sector-size 4096 --use-all
```

Linux only. Use an offline, detached CloudOS raw `.raw`/`.img` file, an absent workspace path on a local filesystem that supports sparse files, hole punching, directory sync and hard links (for example ext4), and the distribution's `/usr/sbin/ntfsresize`. Do not run against a file in use by a hypervisor or another writer. The helper opens the source read-only, rejects devices and symlinks, creates a private workspace, and uses no loop devices or mounts. The workspace may temporarily need space for both the raw copy and a separate P4 file. `--sector-size` defaults to 512.

The source is the recovery copy and is never modified. Intent (`00-intent.json`), GPT write (`10-gpt.json`), NTFS write (`20-ntfs.json`), and independent GPT/NTFS readback (`30-verified.json`) are synced to the workspace. The helper runs `ntfsresize --no-action` on the P4 copy before any GPT boundary change and does not force past NTFS checks. Only a verified image is published as `expanded.raw` without overwrite. Exit 0 returns the output path, original/proposed partition geometry, verified volume size and `ntfsCheckRecommended: true`: `ntfsresize` schedules a Windows consistency check. The output has the original disk and partition identities; do not expose it and the source to the same guest at once.

If interrupted, do not boot or reuse staged artifacts. Start again from the untouched source with a new workspace. There is no in-place resume and no rollback that shrinks a resized partition. If interrupted during publication, `expanded.raw` can exist only after verification was synced; rerun from source if the outcome is uncertain. This is an image rehearsal, not release acceptance or a proof that Windows boots or that a baseline catalog remains valid.

The opt-in Linux `TestExpansionLoopPartitionRereadAndRestart` test is separate from the command. It requires a diskless guest booted with `rdinit=/expand-loop-init`, tmpfs scratch, the kernel `loop` and `ntfs3` drivers, and `mkntfs`, `ntfscp`, and `ntfsresize`. It allocates only read-only loops backed by its own regular tmpfs files, checks P4 through sysfs and `BLKGETSIZE64` before and after `BLKRRPART`, and reads a file marker from a read-only NTFS mount. It injects a failure after the synced GPT checkpoint but before NTFS growth, checks that nothing was published, then restarts from the original into a fresh workspace and mounts the recovered result to recheck the marker. This verifies restart from source, not in-place recovery or power-loss durability.

## Preview a real disk without writes

```sh
cloudos-expand preview --target /dev/sda --target-root /mnt/offline --add-gib 8
cloudos-expand preview --target /dev/sda --target-root /mnt/offline --use-all
```

Run from Linux maintenance media with read access to the devices. Mount the selected installation's P3 ext4 root separately, read-only with journal replay disabled (`ro,noload`). Leave its ESP and WINCACHE unmounted. Use the whole-disk node, not a partition, alias, image, or loop device. The helper does not mount, unmount, repair, or write anything. It currently recognizes the installer-generated `native-vhdx.json` registration; factory and legacy registrations are not supported.

Exit 0 prints one JSON object. It reports the disk sequence and registered GUIDs, NTFS volume serial, disk capacity and sector size, current/proposed P4 capacities and inclusive LBAs, the adjacent capacity available to P4 after reserving GPT metadata, and whether both valid GPT copies still describe the old disk end. Nonidentical copies, a nonempty replacement GPT destination on a grown disk, extra partitions, stale kernel boundaries, and a mounted or claimed cache are rejected. `--add-gib` is a positive whole GiB amount; `--use-all` can return zero additional bytes on a full layout. `currentVolumeBytes` is the NTFS boot-record volume span, not the size of a Windows VHDX. `volumeFreeBytes` is `null`; `layoutSystemReserveBytes` is the existing layout constant, not a live accounting of per-instance commitments. Errors exit nonzero, use stderr, and do not emit a preview.

For real disks, `applySupported` is always `false`. `apply` and `recover` explicitly fail without opening a target. A preview is not readiness or permission to write. The release path still needs a controlled offline environment with a shared maintenance lock, persisted intent and GPT backup on P3, concurrent-task and pending-handoff checks, NTFS dirty/hibernation checks without forced repair, partition-table reread and NTFS growth verification, and forward-only interruption recovery. It also needs post-mount free-space and instance/baseline verification. This command does not integrate with the GUI, adjust logical quotas, or configure the installer.
