# Ubuntu graphical root fixture

Run from the repository root on Windows with Python 3.11+, Git GnuPG, curl and QEMU for Windows. Use a non-existing output directory on a volume with at least 16 GiB free:

```powershell
python -B cloudos/tests/linuxdesktop/ubuntu/build.py --qemu .tmp/layerboot-tools/qemu-2025 --output .tmp/linux-desktops/ubuntu
```

The builder verifies Canonical's pinned UEC signing fingerprint and both SHA-256 manifests for the dated Noble minimal cloud image and bootstrap kernel. APT verifies Ubuntu archive signatures and package hashes. Package revisions follow Noble updates/security at build time; the build serial log records installed versions. No host home directory, existing VM, physical drive or shared folder is passed to QEMU. The build VM has outbound networking; the separate acceptance boot has none. Intermediate files stay in the printed private work directory. The build refuses to replace a destination directory.

`root.ext4` is a filesystem, not a partitioned disk. `kernel` and `initrd` come from the same installed Ubuntu kernel version. For a direct boot attach the filesystem as a writable virtio disk, select standard VGA, and pass `root=/dev/vda rw console=tty0 console=ttyS0,115200`. The graphical desktop on VT1 logs in as the unprivileged `desktop` user. Do not pass `desktop_proof=1` for normal interactive use: that opt-in systemd unit queries the live X11 window manager, terminal window and screen dimensions, prints the actual kernel command line on ttyS0, waits four seconds, and powers off the guest normally. The published log and hashes correspond to the direct-boot test, not a GRUB/CloudOS restore or persistence integration test.

When the CloudOS initramfs supplies `/run/cloudos-instance`, the same unit is enabled automatically. It cross-checks the recorded instance ID and mode against `/proc/cmdline`, prints `MARKER_PRIOR=absent` or the previous ID, and atomically writes the current ID to `/var/lib/cloudos-desktop-marker` before printing `MARKER_WRITE=<id>`. A fresh restore overlay should always report `absent`; repeated persist boots on the same instance and slot should return the prior ID. A standalone acceptance boot never seeds the marker in the base filesystem.
