package factorynative

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"clouddesktop/cloudos/core/internal/vhdx"
)

func TestEmitDisposableInstanceOption(t *testing.T) {
	dir := os.Getenv("CLOUDOS_TEST_INSTANCE_OPTION_DIR")
	if dir == "" {
		t.Skip("offline UEFI fixture only")
	}
	file, err := os.Open(filepath.Join(dir, "disk.raw"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var gptHeader [92]byte
	if _, err = file.ReadAt(gptHeader[:], 512); err != nil || string(gptHeader[:8]) != "EFI PART" {
		t.Fatal("expected disposable GPT")
	}
	var entry [128]byte
	if _, err = file.ReadAt(entry[:], 1024); err != nil {
		t.Fatal(err)
	}
	part := partition{number: 1, first: le.Uint64(entry[32:]), count: le.Uint64(entry[40:]) - le.Uint64(entry[32:]) + 1, id: vhdx.GUID(entry[16:32])}
	poolID := os.Getenv("CLOUDOS_TEST_POOL_ID")
	if poolID == "" {
		poolID = strings.Repeat("a", 32)
	}
	instID := os.Getenv("CLOUDOS_TEST_INSTANCE_ID")
	if instID == "" {
		instID = strings.Repeat("b", 32)
	}
	outName := os.Getenv("CLOUDOS_TEST_OPTION_FILE")
	if outName == "" {
		outName = "option.bin"
	}
	target := InstanceBCDTarget{PoolID: poolID, InstanceID: instID}
	option := instanceEFIOption(part, instanceEFILoader(target))
	out, err := os.OpenFile(filepath.Join(dir, outName), os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	if _, err = out.Write(option); err != nil {
		t.Fatal(err)
	}
}
