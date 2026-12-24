package linuxboot

import (
	"crypto/sha256"
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestGUIReturnFiles(t *testing.T) {
	const root = "c0d00512-6d4d-4fd1-8b00-182020261804"
	const cfg = `set quiet=1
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
    if search --no-floppy --fs-uuid --set=root c0d00512-6d4d-4fd1-8b00-182020261804; then
        if linux /boot/cloudos-gui/vmlinuz root=UUID=c0d00512-6d4d-4fd1-8b00-182020261804 rootfstype=ext4 ro boot=local noresume panic=15 systemd.unit=multi-user.target; then
            initrd /boot/cloudos-gui/initrd.img
        fi
    fi
}
`
	hash := func(data string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(data))) }
	file := func(data string) *os.File { return envFile(t, []byte(data)) }
	manifest := GUIReturnManifest{RootFSUUID: root, KernelSHA256: hash("kernel"), InitrdSHA256: hash("initrd")}
	kernel, initrd := file("kernel"), file("initrd")
	if err := VerifyGUIReturnFiles(manifest, file(cfg), kernel, initrd); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{strings.Replace(cfg, root, "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa", 1), cfg + "reboot\n", "configfile /EFI/qa-return/check.cfg\n", strings.Replace(cfg, "boot=local", "boot=cloudos", 1)} {
		if err := VerifyGUIReturnFiles(manifest, file(bad), kernel, initrd); err == nil {
			t.Fatal("accepted non-product return config")
		}
	}
	for _, bad := range []GUIReturnManifest{{RootFSUUID: root}, {root, hash("other"), hash("initrd")}, {root, hash("kernel"), hash("other")}, {strings.ToUpper(root), hash("kernel"), hash("initrd")}, {root, hash("kernel"), hash("")}} {
		if err := VerifyGUIReturnFiles(bad, file(cfg), kernel, initrd); err == nil {
			t.Fatal("accepted incomplete or mismatched return manifest")
		}
	}
	if err := VerifyGUIReturnFiles(manifest, file(cfg), nil, initrd); err == nil {
		t.Fatal("accepted missing kernel")
	}
}
