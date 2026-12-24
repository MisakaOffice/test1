package disklayout

import (
	"io"
	"os"
	"testing"
)

func TestInstalledESPMount(t *testing.T) {
	table, err := installedFixture(fixtureBlocks, fixtureMountTable).mountTable(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	check := func(id uint64, writable bool) error {
		return verifyInstalledESP(table, "259:1", id, writable)
	}
	if err := check(31, false); err != nil {
		t.Fatal(err)
	}
	if check(31, true) == nil {
		t.Fatal("accepted read-only ESP for writes")
	}
	table[1].VFSOptions = "rw,relatime"
	table[3].Target = "/boot/efi-backup"
	if err := check(31, true); err != nil {
		t.Fatal(err)
	}
	if check(32, false) == nil {
		t.Fatal("accepted a different opened mount")
	}
	table[1].ID = 0
	if check(0, false) == nil {
		t.Fatal("accepted missing mount ID")
	}
	table[1].ID = 31
	table[3].Target = "/boot/efi/EFI/Microsoft/Boot"
	if check(31, false) == nil {
		t.Fatal("accepted nested mount outside the Debian return chain")
	}
}

func TestWindowsDiskOnlyExposesReadAt(t *testing.T) {
	file, err := os.CreateTemp(t.TempDir(), "whole")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err := file.WriteString("GPT"); err != nil {
		t.Fatal(err)
	}
	var disk io.ReaderAt = readOnlyDisk{file}
	switch disk.(type) {
	case io.Writer, io.WriterAt, io.Closer, interface{ Fd() uintptr }:
		t.Fatal("exposed raw disk handle or write access")
	}
	var buf [2]byte
	if _, err := disk.ReadAt(buf[:], 1); err != nil || string(buf[:]) != "PT" {
		t.Fatalf("read pinned disk: %q, %v", buf, err)
	}
}

func TestIdleSelectorMustStillBeVisible(t *testing.T) {
	esp, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer esp.Close()
	if err := esp.MkdirAll("EFI/debian", 0700); err != nil {
		t.Fatal(err)
	}
	if err := esp.WriteFile(linuxSelectorPath, emptyLinuxEnv(), 0600); err != nil {
		t.Fatal(err)
	}
	env, err := esp.Open(linuxSelectorPath)
	if err != nil {
		t.Fatal(err)
	}
	defer env.Close()
	if err := verifyIdleLinuxSelector(esp, env); err != nil {
		t.Fatal(err)
	}
	if err := esp.WriteFile(linuxSelectorPath, []byte("armed"), 0600); err != nil {
		t.Fatal(err)
	}
	if verifyIdleLinuxSelector(esp, env) == nil {
		t.Fatal("accepted occupied selector")
	}
	if err := esp.WriteFile(linuxSelectorPath, emptyLinuxEnv(), 0600); err != nil {
		t.Fatal(err)
	}
	other, err := esp.Create("other")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if _, err := other.Write(emptyLinuxEnv()); err != nil {
		t.Fatal(err)
	}
	if verifyIdleLinuxSelector(esp, other) == nil {
		t.Fatal("accepted a different empty file")
	}
}

func TestInstalledLinuxReturnMatchesCurrentDefaultAndBoundOption(t *testing.T) {
	esp := blockDevice{Start512: 2048, SizeBytes: 64 << 20, PartGUID: fixtureIdentity.ESPPARTUUID}
	plan := Plan{}
	plan.Partitions[0] = Partition{OffsetBytes: 1 << 20, SizeBytes: 64 << 20}
	option := cloudInstallBootOption(plan, 512, esp.PartGUID)
	state := installFirmware{current: 8, order: []uint16{8, 9}, entries: map[uint16][]byte{8: option}}
	if err := matchLinuxReturn(state, "0008", esp, 512); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"", "malformed", "0009"} {
		if matchLinuxReturn(state, id, esp, 512) == nil {
			t.Fatal("accepted wrong registration", id)
		}
	}
	state.order = []uint16{9, 8}
	if matchLinuxReturn(state, "0008", esp, 512) == nil {
		t.Fatal("accepted non-default installed return")
	}
	state.order = []uint16{8, 9}
	state.entries[9] = option
	if matchLinuxReturn(state, "0008", esp, 512) == nil {
		t.Fatal("accepted ambiguous target")
	}
	delete(state.entries, 9)
	esp.Start512++
	if matchLinuxReturn(state, "0008", esp, 512) == nil {
		t.Fatal("accepted different ESP extent")
	}
}
