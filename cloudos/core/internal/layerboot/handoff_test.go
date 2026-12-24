package layerboot

import (
	"bytes"
	"debug/pe"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testVolume = "aabbccdd-1122-3344-8899-001122334455"

func TestConfigExplicitlyBindsVolumeDirectoryAndActiveLayer(t *testing.T) {
	data, err := Config(strings.ToUpper(testVolume), `\systems\D15`, "r-initial-guest.qcow2")
	want := "protocol=1\nvolume=" + testVolume + "\ndir=\\systems\\D15\nimage=r-initial-guest.qcow2\n"
	if err != nil || string(data) != want {
		t.Fatalf("config = %q, %v", data, err)
	}
}

func TestConfigAllowsImportedIDAndLongVersionNamesWithinEFILimits(t *testing.T) {
	directory := `\systems\` + strings.Repeat("d", 128)
	image := "role-" + strings.Repeat("v", 128) + "-guest.qcow2"
	if _, err := Config(testVolume, directory, image); err != nil {
		t.Fatalf("firmware-compatible managed identifiers rejected: %v", err)
	}
	for _, oversized := range [][2]string{{`\` + strings.Repeat("d", 255), image}, {directory, strings.Repeat("v", 250) + ".qcow2"}} {
		if _, err := Config(testVolume, oversized[0], oversized[1]); err == nil {
			t.Fatal("accepted an EFI field over 255 bytes")
		}
	}
}

func TestConfigRejectsAmbiguousVolumeAndPaths(t *testing.T) {
	for _, parts := range [][3]string{
		{"00000000-0000-0000-0000-000000000000", `\images`, "active.qcow2"},
		{"not-a-partition-guid", `\images`, "active.qcow2"},
		{testVolume, `\images\..\efi`, "active.qcow2"},
		{testVolume, `C:\images`, "active.qcow2"},
		{testVolume, `\images\\demo`, "active.qcow2"},
		{testVolume, `\images.`, "active.qcow2"},
		{testVolume, `\images`, "active.qcow2\nvolume=other"},
		{testVolume, `\images`, `..\active.qcow2`},
		{testVolume, `\images`, "active.raw"},
	} {
		if _, err := Config(parts[0], parts[1], parts[2]); err == nil {
			t.Errorf("accepted %+v", parts)
		}
	}
}

func fixtureEFI(t *testing.T) string {
	t.Helper()
	header := pe.OptionalHeader64{Magic: 0x20b, Subsystem: pe.IMAGE_SUBSYSTEM_EFI_APPLICATION, NumberOfRvaAndSizes: 16, AddressOfEntryPoint: 0x1000}
	var file bytes.Buffer
	prefix := make([]byte, 128)
	copy(prefix, "MZ")
	binary.LittleEndian.PutUint32(prefix[60:], 128)
	file.Write(prefix)
	file.WriteString("PE\x00\x00")
	if err := binary.Write(&file, binary.LittleEndian, pe.FileHeader{Machine: pe.IMAGE_FILE_MACHINE_AMD64, SizeOfOptionalHeader: uint16(binary.Size(header))}); err != nil {
		t.Fatal(err)
	}
	if err := binary.Write(&file, binary.LittleEndian, header); err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(t.TempDir(), "fixture.efi")
	if err := os.WriteFile(name, file.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	return name
}

func TestStageOnlyCreatesNewBundleWithoutReplacingExistingContent(t *testing.T) {
	output := filepath.Join(t.TempDir(), "export")
	request := BundleRequest{Output: output, Loader: fixtureEFI(t), Volume: testVolume, Directory: `\systems\demo`, Image: "guest.qcow2"}
	result, err := Stage(request)
	if err != nil || result.Status != "staged" || result.BootNext || result.WindowsReady {
		t.Fatalf("stage = %+v, %v", result, err)
	}
	config := filepath.Join(output, "EFI", "CloudOS", "layerboot.cfg")
	contents, err := os.ReadFile(config)
	if err != nil || !bytes.Contains(contents, []byte("image=guest.qcow2\n")) {
		t.Fatalf("config = %q, %v", contents, err)
	}
	if _, err := os.Stat(filepath.Join(output, "EFI", "CloudOS", "CloudOSLayer.efi")); err != nil {
		t.Fatal(err)
	}
	request.Image = "other.qcow2"
	if _, err := Stage(request); err == nil {
		t.Fatal("overwrote an existing bundle")
	}
	after, err := os.ReadFile(config)
	if err != nil || !bytes.Equal(after, contents) {
		t.Fatal("existing boot selection changed")
	}
}

func TestStageRejectsNonEfiBeforeCreatingOutput(t *testing.T) {
	directory := t.TempDir()
	loader := filepath.Join(directory, "not.efi")
	if err := os.WriteFile(loader, []byte("MZ"), 0600); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(directory, "export")
	if _, err := Stage(BundleRequest{Output: output, Loader: loader, Volume: testVolume, Directory: `\systems`, Image: "guest.qcow2"}); err == nil {
		t.Fatal("accepted invalid loader")
	}
	if _, err := os.Lstat(output); !os.IsNotExist(err) {
		t.Fatalf("a failed stage left a visible selection: %v", err)
	}
}
