package disklayout

import (
	"debug/pe"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
	for _, required := range []string{
		`^\(([^,]+),gpt1\)/EFI/debian$`, `probe --set=source_esp --part-uuid`, `probe --set=source_cloud --part-uuid`, fixtureIdentity.ESPPARTUUID, fixtureIdentity.CloudPARTUUID,
		`candidate="${cloud_disk},gpt3"`, `set root="$candidate"`, "/boot/vmlinuz-6.1.0-57-amd64 root=PARTUUID=" + fixtureIdentity.CloudPARTUUID,
		"/boot/initrd.img-6.1.0-57-amd64", "halt",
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
