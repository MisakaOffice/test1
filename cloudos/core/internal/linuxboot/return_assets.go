package linuxboot

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

// GUIReturnManifest carries the product base receipt's P3 UUID and kernel map.
// The caller authenticates that receipt and independently verifies the P3 identity.
type GUIReturnManifest struct {
	RootFSUUID   string
	KernelSHA256 string
	InitrdSHA256 string
}

// VerifyGUIReturnFiles checks only gui-native-media's product return assets.
// The caller supplies pinned regular files from the verified ESP and P3 under
// its storage lock. A nil error is not authorization to arm grubenv or reboot.
func VerifyGUIReturnFiles(manifest GUIReturnManifest, config, kernel, initrd *os.File) error {
	if !validUUID(manifest.RootFSUUID) {
		return errors.New("invalid GUI root filesystem UUID")
	}
	for _, digest := range []string{manifest.KernelSHA256, manifest.InitrdSHA256} {
		if len(digest) != 2*sha256.Size || strings.ToLower(digest) != digest {
			return errors.New("missing or invalid product SHA-256")
		}
		if _, err := hex.DecodeString(digest); err != nil {
			return errors.New("invalid product SHA-256")
		}
	}
	want := fmt.Sprintf(`set quiet=1
set superusers=""
set default=0
set timeout=0
set cloud_esp=""
if regexp --set=1:cloud_esp '^\(([^)]+)\)/EFI/CloudOS$' "$prefix"; then
    set cloud_esp="(${cloud_esp})"
fi
if [ -n "$cloud_esp" ]; then
    set defaultboot_env="${cloud_esp}/EFI/CloudOS/defaultboot.env"
    set defaultboot_conf="${cloud_esp}/EFI/CloudOS/defaultboot.conf"
    set defaultboot_efi="${cloud_esp}/EFI/CloudOS/defaultboot.efi"
    set defaultboot_skip=""
    set skip=""
    if [ -f "$defaultboot_env" ]; then
        if load_env -f "$defaultboot_env" skip; then
            if [ "$skip" = "1" ]; then
                set defaultboot_skip="1"
                set skip=""
                save_env -f "$defaultboot_env" skip
            fi
        fi
    fi
    if [ -z "$defaultboot_skip" ]; then
        if [ -f "$defaultboot_conf" ]; then
            if [ -f "$defaultboot_efi" ]; then
                chainloader "$defaultboot_efi"
                boot
            fi
        fi
    fi
fi
menuentry 'CloudOS GUI' --unrestricted {
    if search --no-floppy --fs-uuid --set=root %[1]s; then
        if linux /boot/cloudos-gui/vmlinuz root=UUID=%[1]s rootfstype=ext4 ro boot=local noresume panic=15 systemd.unit=multi-user.target; then
            initrd /boot/cloudos-gui/initrd.img
        fi
    fi
}
`, manifest.RootFSUUID)
	for _, artifact := range []struct {
		name   string
		file   *os.File
		digest string
	}{
		{"EFI/CloudOS/grub.cfg", config, fmt.Sprintf("%x", sha256.Sum256([]byte(want)))},
		{"boot/cloudos-gui/vmlinuz", kernel, manifest.KernelSHA256},
		{"boot/cloudos-gui/initrd.img", initrd, manifest.InitrdSHA256},
	} {
		info, err := artifact.file.Stat()
		if err != nil {
			return fmt.Errorf("stat %s: %w", artifact.name, err)
		}
		if !info.Mode().IsRegular() || info.Size() <= 0 || (artifact.file == config && info.Size() != int64(len(want))) {
			return fmt.Errorf("invalid product file %s", artifact.name)
		}
		hash := sha256.New()
		count, err := io.Copy(hash, io.NewSectionReader(artifact.file, 0, info.Size()))
		if err != nil || count != info.Size() || hex.EncodeToString(hash.Sum(nil)) != artifact.digest {
			return fmt.Errorf("cannot verify product file %s", artifact.name)
		}
	}
	return nil
}
