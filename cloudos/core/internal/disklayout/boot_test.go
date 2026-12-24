package disklayout

import (
	"crypto/sha256"
	"debug/pe"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstalledExecutableReadbackIncludesFleet(t *testing.T) {
	fixture := func() *os.Root {
		root, err := os.OpenRoot(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { root.Close() })
		for _, name := range []string{"usr/lib/systemd/systemd", "usr/local/libexec/cloudos-runtime", "usr/local/libexec/cloudos-systems", "usr/local/libexec/cloudos-fleet"} {
			if err := root.MkdirAll(filepath.Dir(name), 0755); err != nil {
				t.Fatal(err)
			}
			if err := root.WriteFile(name, []byte(name), 0755); err != nil {
				t.Fatal(err)
			}
		}
		return root
	}
	source, installed := fixture(), fixture()
	if err := verifyInstalledExecutables(source, installed); err != nil {
		t.Fatal(err)
	}
	const agent = "usr/local/libexec/cloudos-fleet"
	if err := installed.Remove(agent); err != nil {
		t.Fatal(err)
	}
	if err := verifyInstalledExecutables(source, installed); err == nil || !strings.Contains(err.Error(), agent) {
		t.Fatal("missing fleet client not detected")
	}
	installed = fixture()
	const systems = "usr/local/libexec/cloudos-systems"
	if err := installed.WriteFile(systems, []byte("changed"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := verifyInstalledExecutables(source, installed); err == nil || !strings.Contains(err.Error(), systems) {
		t.Fatalf("expected a readback error for changed systems helper: %v", err)
	}
	const selector = "usr/local/libexec/cloudos-factory.efi"
	for _, path := range []string{selector, selector + ".sha256", "usr/local/libexec/cloudos-factory-native"} {
		for _, root := range []*os.Root{source, installed} {
			if err := root.WriteFile(path, []byte(path), 0644); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := installed.WriteFile(systems, []byte(systems), 0755); err != nil {
		t.Fatal(err)
	}
	if err := verifyInstalledExecutables(source, installed); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{selector, selector + ".sha256", "usr/local/libexec/cloudos-factory-native"} {
		if err := installed.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := verifyInstalledExecutables(source, installed); err == nil || !strings.Contains(err.Error(), path) {
			t.Fatalf("missing %s not detected: %v", path, err)
		}
		if err := installed.WriteFile(path, []byte(path), 0644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDebianBootArtifactsFailClosed(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if _, err := loadDebianBoot(root); err == nil {
		t.Fatal("accepted a source without Debian boot files")
	}
	writeBootFixture(t, root, true)
	if _, err := loadDebianBoot(root); err == nil {
		t.Fatal("accepted an unsigned kernel")
	}
	writeBootFixture(t, root, false)
	boot, err := loadDebianBoot(root)
	if err != nil || boot.version != "6.1.0-57-amd64" {
		t.Fatalf("valid boot source was not selected: %s, %v", boot.version, err)
	}
}

func TestInstallBootFingerprintIncludesInitramfs(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	writeBootFixture(t, root, false)
	before, err := loadDebianBoot(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile("boot/initrd.img-"+before.version, []byte("different initramfs"), 0644); err != nil {
		t.Fatal(err)
	}
	after, err := loadDebianBoot(root)
	if err != nil {
		t.Fatal(err)
	}
	if before.fingerprint() == after.fingerprint() {
		t.Fatal("initramfs changes did not invalidate the install confirmation")
	}
}

func TestStageDebianBootFilesAndExactP3Config(t *testing.T) {
	esp, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer esp.Close()
	boot := debianBoot{version: "6.1.0-57-amd64", shim: []byte("shim bytes"), grub: []byte("grub bytes")}
	if err := boot.stage(esp, fixtureIdentity); err != nil {
		t.Fatal(err)
	}
	for file, want := range map[string]string{"shimx64.efi": "shim bytes", "grubx64.efi": "grub bytes"} {
		data, err := esp.ReadFile("EFI/debian/" + file)
		if err != nil || string(data) != want {
			t.Fatalf("EFI artifact %s changed: %q, %v", file, data, err)
		}
	}
	config, err := esp.ReadFile("EFI/debian/grub.cfg")
	if err != nil {
		t.Fatal(err)
	}
	text := string(config)
	env, err := esp.ReadFile("EFI/debian/cloudos-linux.env")
	if err != nil || len(env) != 1024 || !strings.HasPrefix(string(env), "# GRUB Environment Block\nnext_entry=\n") {
		t.Fatal("missing preallocated empty Linux selector", err)
	}
	clear := strings.Index(text, "save_env -f")
	verify := strings.Index(text, "set next_entry=unverified")
	selected := strings.Index(text, "linux /cloudos-linux/")
	chainload := strings.Index(text, `chainloader "$defaultboot_efi"`)
	normal := strings.Index(text, "linux /boot/vmlinuz-")
	if clear < 0 || verify < clear || selected < verify || chainload < selected || normal < chainload || !strings.Contains(text, "[ -z \"$next_entry\" ]") {
		t.Fatal("selector must consume and reread one-shot before Linux; preserve installed return")
	}
	for _, required := range []string{
		`^\(([^,]+),gpt1\)/EFI/debian$`, `probe --set=source_esp --part-uuid`, `probe --set=source_cloud --part-uuid`, fixtureIdentity.ESPPARTUUID, fixtureIdentity.CloudPARTUUID,
		`candidate="${cloud_disk},gpt3"`, `set root="$candidate"`, "/boot/vmlinuz-6.1.0-57-amd64 root=PARTUUID=" + fixtureIdentity.CloudPARTUUID,
		"/boot/initrd.img-6.1.0-57-amd64", "halt", `set defaultboot_env="${esp_root}/EFI/CloudOS/defaultboot.env"`,
		`set defaultboot_conf="${esp_root}/EFI/CloudOS/defaultboot.conf"`, `set defaultboot_efi="${esp_root}/EFI/CloudOS/defaultboot.efi"`,
		`save_env -f "$defaultboot_env" skip`, `[ -f "$defaultboot_conf" ]`, `[ -f "$defaultboot_efi" ]`,
	} {
		if !strings.Contains(text, required) {
			t.Fatalf("GRUB config is missing %q:\n%s", required, text)
		}
	}
	if strings.Contains(text, "search ") || strings.Contains(text, "configfile ") || strings.Contains(text, fixtureIdentity.CachePARTUUID) {
		t.Fatalf("GRUB config tries a fallback or references the cache: %s", text)
	}
	if err := boot.stage(esp, fixtureIdentity); err == nil {
		t.Fatal("boot staging replaced preexisting target files")
	}
	boot.version = "6.1; reboot"
	if _, err := boot.config(fixtureIdentity); err == nil {
		t.Fatal("accepted a kernel name containing GRUB commands")
	}
}

func TestStageDebianBootStagesDefaultBootSelector(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	writeBootFixture(t, root, false)
	selector := fakeEFIImage()
	if err := root.MkdirAll(filepath.Dir(defaultBootSelectorPath), 0755); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile(defaultBootSelectorPath, selector, 0644); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile(defaultBootSelectorReceipt, []byte(strings.Repeat("0", 64)+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadDebianBoot(root); err == nil {
		t.Fatal("accepted a default boot selector with a mismatched receipt")
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(selector))
	if err := root.WriteFile(defaultBootSelectorReceipt, []byte(digest+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	boot, err := loadDebianBoot(root)
	if err != nil || len(boot.defaultBootSelector) != len(selector) {
		t.Fatalf("did not load verified default boot selector: %v", err)
	}
	esp, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer esp.Close()
	if err := boot.stage(esp, fixtureIdentity); err != nil {
		t.Fatal(err)
	}
	staged, err := esp.ReadFile("EFI/CloudOS/defaultboot.efi")
	if err != nil || string(staged) != string(selector) {
		t.Fatalf("default boot selector was not staged on ESP: %v", err)
	}
	if _, err := esp.ReadFile("EFI/CloudOS/defaultboot.conf"); err == nil {
		t.Fatal("default boot was armed during installation")
	}
}

func writeBootFixture(t *testing.T, root *os.Root, unsignedKernel bool) {
	t.Helper()
	for _, name := range []string{"usr/lib/os-release", debianShimPath, debianGRUBPath, "boot/vmlinuz-6.1.0-57-amd64", "boot/initrd.img-6.1.0-57-amd64"} {
		if err := root.MkdirAll(filepath.Dir(name), 0755); err != nil {
			t.Fatal(err)
		}
		data := fakeEFIImage()
		if (unsignedKernel && strings.Contains(name, "vmlinuz")) || strings.Contains(name, "initrd") {
			data = []byte("not a signed PE executable")
		}
		if name == "usr/lib/os-release" {
			data = []byte("ID=debian\n")
		}
		if err := root.WriteFile(name, data, 0644); err != nil {
			t.Fatal(err)
		}
	}
}

func fakeEFIImage() []byte {
	const coffOffset = 0x80
	const optionalSize = 240
	const certificateOffset = 512
	data := make([]byte, certificateOffset+16)
	copy(data, "MZ")
	binary.LittleEndian.PutUint32(data[0x3c:], coffOffset)
	copy(data[coffOffset:], "PE\x00\x00")
	binary.LittleEndian.PutUint16(data[coffOffset+4:], pe.IMAGE_FILE_MACHINE_AMD64)
	binary.LittleEndian.PutUint16(data[coffOffset+20:], optionalSize)
	hdr := data[coffOffset+24:]
	binary.LittleEndian.PutUint16(hdr, 0x20b)
	binary.LittleEndian.PutUint16(hdr[68:], pe.IMAGE_SUBSYSTEM_EFI_APPLICATION)
	binary.LittleEndian.PutUint32(hdr[108:], 16)
	binary.LittleEndian.PutUint32(hdr[144:], certificateOffset)
	binary.LittleEndian.PutUint32(hdr[148:], 16)
	binary.LittleEndian.PutUint32(data[certificateOffset:], 12)
	binary.LittleEndian.PutUint16(data[certificateOffset+4:], 0x0200)
	binary.LittleEndian.PutUint16(data[certificateOffset+6:], 2)
	return data
}

func TestStageDebianBootRejectsMalformedSignedPE(t *testing.T) {
	for _, offset := range []int{0, 0x84, 0x80 + 24 + 68, 0x80 + 24 + 144, 512 + 6} {
		image := fakeEFIImage()
		image[offset] ^= 0xff
		if err := checkEFISignatureTable(strings.NewReader(string(image)), int64(len(image))); err == nil {
			t.Fatalf("accepted malformed PE data at offset %d", offset)
		}
	}
}

func TestBootFileMustMatchDebianPackageInventory(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	const file = "shim.efi"
	if err := root.WriteFile(file, []byte("abc"), 0600); err != nil {
		t.Fatal(err)
	}
	const checksums = "900150983cd24fb0d6963f7d28e17f72  shim.efi\n"
	if err := verifyBootPackageChecksum(root, []byte(checksums), file); err != nil {
		t.Fatal(err)
	}
	if err := verifyBootPackageChecksum(root, []byte(checksums+checksums), file); err == nil {
		t.Fatal("accepted an ambiguous package artifact")
	}
	if err := root.WriteFile(file, []byte("different"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := verifyBootPackageChecksum(root, []byte(checksums), file); err == nil {
		t.Fatal("accepted a file different from the package record")
	}
}
