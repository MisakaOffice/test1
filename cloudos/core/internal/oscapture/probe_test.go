package oscapture

import (
	"bytes"
	"io"
	"os"
	"strings"
	"testing"
)

func TestCleanNTFSJournalRequiresBothRestartPages(t *testing.T) {
	empty := bytes.Repeat([]byte{0xff}, 64<<10)
	if err := cleanJournal(empty); err != nil {
		t.Fatal(err)
	}
	empty[len(empty)-1] = 0
	if err := cleanJournal(empty); err == nil {
		t.Fatal("an all-FF prefix is not enough")
	}
	first := testRestart(64 << 10)
	log := append(bytes.Clone(first), first...)
	log = append(log, make([]byte, 64<<10-len(log))...)
	if err := cleanJournal(log); err != nil {
		t.Fatal(err)
	}
	le.PutUint64(log[4096+56:], 42)
	le.PutUint16(log[4096+56+14:], 0)
	if err := cleanJournal(log); err == nil {
		t.Fatal("latest restart page needs recovery")
	}
	log[510] ^= 1
	if err := cleanJournal(log); err == nil {
		t.Fatal("torn restart page accepted")
	}
}

func TestJournalReadRejectsTruncationAndOverlongData(t *testing.T) {
	journal := bytes.Repeat([]byte{0xff}, 128<<10)
	for _, capacity := range []int{64 << 10, 128<<10 - 1, 128<<10 + 1} {
		if err := checkJournalStream(bytes.NewReader(journal), int64(capacity)); err == nil {
			t.Fatalf("accepted journal size %d for %d actual bytes", capacity, len(journal))
		}
	}
	if err := checkJournalStream(bytes.NewReader(journal), int64(len(journal))); err != nil {
		t.Fatal(err)
	}
	journal[len(journal)-1] = 0
	if err := checkJournalStream(bytes.NewReader(journal), int64(len(journal))); err == nil {
		t.Fatal("accepted nonempty tail after all-FF prefix")
	}
	if err := checkJournalStream(io.LimitReader(bytes.NewReader(journal), 16), int64(len(journal))); err == nil {
		t.Fatal("accepted missing restart page")
	}
}

func testRestart(size uint64) []byte {
	page := make([]byte, 4096)
	copy(page, "RSTR")
	le.PutUint16(page[4:], 32)
	le.PutUint16(page[6:], 9)
	le.PutUint32(page[16:], 4096)
	le.PutUint32(page[20:], 512)
	le.PutUint16(page[24:], 56)
	le.PutUint16(page[26:], 1)
	le.PutUint16(page[28:], 1)
	le.PutUint16(page[32:], 123)
	for index := 512; index <= len(page); index += 512 {
		le.PutUint16(page[index-2:], 123)
	}
	area := page[56:]
	le.PutUint64(area, 1)
	le.PutUint16(area[8:], 1)
	le.PutUint16(area[10:], 0xffff)
	le.PutUint16(area[12:], 0)
	le.PutUint16(area[14:], 2)
	le.PutUint32(area[16:], 50)
	le.PutUint16(area[20:], 224)
	le.PutUint16(area[22:], 64)
	le.PutUint64(area[24:], size)
	le.PutUint16(area[36:], 48)
	le.PutUint16(area[38:], 48)
	client := area[64:]
	le.PutUint16(client[16:], 0xffff)
	le.PutUint16(client[18:], 0xffff)
	le.PutUint32(client[28:], 8)
	copy(client[32:], "N\x00T\x00F\x00S\x00")
	return page
}

func TestLinuxReleaseInformationIsNotShellEvaluated(t *testing.T) {
	name, ok := linuxRelease([]byte("ID=ubuntu\nVERSION_ID=24.04\nPRETTY_NAME=\"Ubuntu 24.04 LTS\"\nEVIL=$(touch /tmp/nope)\n"))
	if !ok || name != "Ubuntu 24.04 LTS" {
		t.Fatalf("unexpected Linux label: %q %t", name, ok)
	}
	if _, ok := linuxRelease([]byte("ID=ext4-data-only\n")); ok {
		t.Fatal("data volume accepted as an installed Linux")
	}
	if _, ok := linuxRelease([]byte("ID=debian\nID=ubuntu\n")); ok {
		t.Fatal("ambiguous Linux release accepted")
	}
}

func TestNTFSFlagRefusals(t *testing.T) {
	for _, flags := range []string{"0x0001", "0x0080", "0x0000\nVolume Flags: 0x0001"} {
		if err := cleanNTFSInfo([]byte("Volume Version: 3.1\nVolume Flags: " + flags)); err == nil {
			t.Fatalf("accepted %q", flags)
		}
	}
	if err := cleanNTFSInfo([]byte("Volume Version: 3.1\nVolume Flags: 0x0000\n")); err != nil {
		t.Fatal(err)
	}
}

func TestInstalledWindowsLoaderVersionFixture(t *testing.T) {
	path := os.Getenv("OSCAPTURE_WINLOAD_FIXTURE")
	if path == "" {
		t.Skip("set OSCAPTURE_WINLOAD_FIXTURE to a Windows x64 winload.efi")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	version, err := windowsVersion(data)
	if err != nil || !strings.Contains(version, "(x64)") {
		t.Fatalf("version=%q: %v", version, err)
	}
	t.Log(version)
}

func TestMountProtectionRejectsUnknownMediumAndRecordsPhysicalDisk(t *testing.T) {
	data := "40 1 0:23 / / rw - overlay overlay rw\n41 40 8:2 / /run/live/medium ro - iso9660 /dev/sda2 ro\n"
	medium, err := liveMedium("boot=live quiet", data)
	if err != nil || medium != "8:2" {
		t.Fatalf("live medium %q: %v", medium, err)
	}
	if _, err := liveMedium("boot=live", strings.ReplaceAll(data, "8:2", "0:25")); err == nil {
		t.Fatal("unknown physical medium accepted")
	}
	if _, err := liveMedium("quiet", data); err == nil {
		t.Fatal("non-Live boot accepted")
	}
}
