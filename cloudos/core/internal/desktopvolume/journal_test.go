package desktopvolume

import (
	"bytes"
	"encoding/binary"
	"errors"
	"strings"
	"testing"
)

const (
	journalFixturePageSize   = 4096
	journalFixtureAreaOffset = 0x30
)

func journalFixture(areaOffset int) []byte {
	log := bytes.Repeat([]byte{0xff}, 64<<10)
	for index, page := range journalFixturePages(log) {
		clear(page)
		copy(page, "RSTR")
		binary.LittleEndian.PutUint16(page[4:], 0x1e)
		binary.LittleEndian.PutUint16(page[6:], 9)
		binary.LittleEndian.PutUint32(page[16:], journalFixturePageSize)
		binary.LittleEndian.PutUint32(page[20:], journalFixturePageSize)
		binary.LittleEndian.PutUint16(page[24:], uint16(areaOffset))
		binary.LittleEndian.PutUint16(page[26:], 1)
		binary.LittleEndian.PutUint16(page[28:], 1)

		area := page[areaOffset:]
		binary.LittleEndian.PutUint64(area, 0x80541d)
		binary.LittleEndian.PutUint16(area[8:], 1)
		binary.LittleEndian.PutUint16(area[10:], 0xffff)
		binary.LittleEndian.PutUint16(area[14:], 2)
		binary.LittleEndian.PutUint32(area[16:], 42)
		binary.LittleEndian.PutUint16(area[20:], 0xe0)
		binary.LittleEndian.PutUint16(area[22:], 0x40)
		binary.LittleEndian.PutUint64(area[24:], 23560192)
		binary.LittleEndian.PutUint32(area[32:], 112)
		binary.LittleEndian.PutUint16(area[36:], 0x30)
		binary.LittleEndian.PutUint16(area[38:], 0x40)
		binary.LittleEndian.PutUint32(area[40:], 2305040157)

		client := area[0x40:]
		binary.LittleEndian.PutUint64(client, 0x805412)
		binary.LittleEndian.PutUint64(client[8:], 0x80541d)
		binary.LittleEndian.PutUint16(client[16:], 0xffff)
		binary.LittleEndian.PutUint16(client[18:], 0xffff)
		binary.LittleEndian.PutUint32(client[28:], 8)
		copy(client[32:], "N\x00T\x00F\x00S\x00")

		sequence := uint16(index + 7)
		binary.LittleEndian.PutUint16(page[0x1e:], sequence)
		for sector := 1; sector <= len(page)/512; sector++ {
			end := sector*512 - 2
			copy(page[0x1e+sector*2:], page[end:end+2])
			binary.LittleEndian.PutUint16(page[end:], sequence)
		}
	}
	return log
}

func journalFixturePages(log []byte) [2][]byte {
	return [2][]byte{log[:journalFixturePageSize], log[journalFixturePageSize : 2*journalFixturePageSize]}
}

func TestCleanLogAcceptsCompactNTFS3RestartArea(t *testing.T) {
	log := journalFixture(journalFixtureAreaOffset)
	for _, page := range journalFixturePages(log) {
		area := page[journalFixtureAreaOffset:]
		binary.LittleEndian.PutUint64(area, 0x100000)
		binary.LittleEndian.PutUint16(area[10:], 0)
		binary.LittleEndian.PutUint16(area[12:], 0xffff)
		binary.LittleEndian.PutUint32(area[16:], 45)
		binary.LittleEndian.PutUint16(area[20:], 0xa0)
		binary.LittleEndian.PutUint64(area[24:], 4<<20)
		binary.LittleEndian.PutUint32(area[32:], 0)
		clear(area[0x40:0xe0])
	}
	if !cleanLog(log) {
		t.Fatal("rejected ntfs3's clean, closed restart pages with the 0xa0-byte area")
	}
}

func TestClassifyJournalAcceptsVerifiedCleanLayouts(t *testing.T) {
	for _, test := range []struct {
		name string
		data []byte
	}{
		{"erased journal prefix", bytes.Repeat([]byte{0xff}, 64<<10)},
		{"Windows 1.1 with distinct USA sequences", journalFixture(journalFixtureAreaOffset)},
		{"client name crosses a sector fixup", journalFixture(0x198)},
	} {
		t.Run(test.name, func(t *testing.T) {
			original := bytes.Clone(test.data)
			if err := classifyJournal(test.data); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(test.data, original) {
				t.Fatal("classifier modified the supplied on-disk bytes")
			}
		})
	}

	log := journalFixture(journalFixtureAreaOffset)
	for _, page := range journalFixturePages(log) {
		area := page[journalFixtureAreaOffset:]
		copy(area[0x30:0xd0], area[0x40:0xe0])
		binary.LittleEndian.PutUint16(area[10:], 0)
		binary.LittleEndian.PutUint16(area[12:], 0xffff)
		binary.LittleEndian.PutUint16(area[14:], 0)
		binary.LittleEndian.PutUint16(area[20:], 0xd0)
		binary.LittleEndian.PutUint16(area[22:], 0x30)
		binary.LittleEndian.PutUint16(area[0x30+20:], 1)
	}
	if err := classifyJournal(log); err != nil {
		t.Fatalf("Windows 2000 closed journal: %v", err)
	}
}

func TestClassifyJournalReportsRecoveryNeeded(t *testing.T) {
	for index := range 2 {
		log := journalFixture(journalFixtureAreaOffset)
		latest := journalFixturePages(log)[index]
		binary.LittleEndian.PutUint64(latest[journalFixtureAreaOffset:], 0x80541e)
		binary.LittleEndian.PutUint16(latest[journalFixtureAreaOffset+14:], 0)
		err := classifyJournal(log)
		if !errors.Is(err, errJournalRecoveryNeeded) || !strings.Contains(err.Error(), "正常重启") {
			t.Fatalf("latest page %d: expected recovery-needed guidance, got %v", index, err)
		}
	}
}

func TestClassifyJournalReportsUnsupportedFormat(t *testing.T) {
	for _, test := range []struct {
		name string
		edit func([]byte)
		want []string
	}{
		{"v2.0 even with clean flag", func(page []byte) {
			binary.LittleEndian.PutUint16(page[26:], 0)
			binary.LittleEndian.PutUint16(page[28:], 2)
		}, []string{"2.0", "可能", "快速启动"}},
		{"unknown minor version", func(page []byte) { binary.LittleEndian.PutUint16(page[26:], 7) }, []string{"1.7"}},
		{"unknown major version", func(page []byte) { binary.LittleEndian.PutUint16(page[28:], 9) }, []string{"9.1"}},
		{"unknown client-array offset", func(page []byte) {
			binary.LittleEndian.PutUint16(page[journalFixtureAreaOffset+22:], 0x20)
		}, []string{"1.1", "0x20"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			log := journalFixture(journalFixtureAreaOffset)
			for _, page := range journalFixturePages(log) {
				test.edit(page)
			}
			err := classifyJournal(log)
			if !errors.Is(err, errJournalUnsupported) || !strings.Contains(err.Error(), "不支持") || strings.Contains(err.Error(), "脏") {
				t.Fatalf("expected unsupported format guidance, got %v", err)
			}
			for _, part := range test.want {
				if !strings.Contains(err.Error(), part) {
					t.Errorf("message %q does not contain %q", err, part)
				}
			}
		})
	}
}

func TestClassifyJournalReportsDisagreeingClientOffsets(t *testing.T) {
	log := journalFixture(journalFixtureAreaOffset)
	page := journalFixturePages(log)[1]
	binary.LittleEndian.PutUint16(page[journalFixtureAreaOffset+22:], 0x20)
	assertMalformedJournal(t, log)
}

func TestClassifyJournalReportsMalformedData(t *testing.T) {
	for _, test := range []struct {
		name string
		edit func([]byte)
	}{
		{"bad signature", func(page []byte) { copy(page, "BAAD") }},
		{"CHKD has no ordinary restart evidence", func(page []byte) { copy(page, "CHKD") }},
		{"wrong USA count", func(page []byte) { binary.LittleEndian.PutUint16(page[6:], 8) }},
		{"USA overlaps the restart area", func(page []byte) { binary.LittleEndian.PutUint16(page[4:], 0x20) }},
		{"torn last sector on the older page", func(page []byte) { page[len(page)-2] ^= 1 }},
		{"reserved USA number", func(page []byte) {
			clear(page[0x1e:0x20])
			for end := 510; end < len(page); end += 512 {
				clear(page[end : end+2])
			}
		}},
		{"restart area exceeds page", func(page []byte) { binary.LittleEndian.PutUint16(page[journalFixtureAreaOffset+20:], 0xffff) }},
		{"restart area truncates client record", func(page []byte) { binary.LittleEndian.PutUint16(page[journalFixtureAreaOffset+20:], 0xdf) }},
		{"sequence bits disagree with log size", func(page []byte) { binary.LittleEndian.PutUint32(page[journalFixtureAreaOffset+16:], 41) }},
		{"current LSN points past usable log size", func(page []byte) { binary.LittleEndian.PutUint64(page[journalFixtureAreaOffset:], 0xbfffff) }},
		{"negative current LSN", func(page []byte) { binary.LittleEndian.PutUint64(page[journalFixtureAreaOffset:], 0x800000000080541d) }},
		{"client restart LSN exceeds current LSN", func(page []byte) {
			binary.LittleEndian.PutUint64(page[journalFixtureAreaOffset+0x40+8:], 0x80541f)
		}},
		{"missing client name", func(page []byte) { clear(page[journalFixtureAreaOffset+0x40+32 : journalFixtureAreaOffset+0x40+40]) }},
		{"mixed journal versions", func(page []byte) { binary.LittleEndian.PutUint16(page[28:], 2) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			log := journalFixture(journalFixtureAreaOffset)
			pages := journalFixturePages(log)
			binary.LittleEndian.PutUint64(pages[1][journalFixtureAreaOffset:], 0x80541e)
			test.edit(pages[0])
			assertMalformedJournal(t, log)
		})
	}

	assertMalformedJournal(t, nil)
	assertMalformedJournal(t, bytes.Repeat([]byte{0xff}, (64<<10)-1))
	partial := bytes.Repeat([]byte{0xff}, 64<<10)
	copy(partial[2*journalFixturePageSize:], "RCRD")
	assertMalformedJournal(t, partial)
}

func assertMalformedJournal(t *testing.T, log []byte) {
	t.Helper()
	err := classifyJournal(log)
	if !errors.Is(err, errJournalMalformed) || !strings.Contains(err.Error(), "无法核验") || !strings.Contains(err.Error(), "管理员检查") {
		t.Fatalf("expected malformed-journal guidance, got %v", err)
	}
}

func TestCleanLogRejectsInconsistentRestartPages(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func([]byte)
	}{
		{"different log page size", func(page []byte) { binary.LittleEndian.PutUint32(page[20:], 8192) }},
		{"same LSN but different state", func(page []byte) {
			binary.LittleEndian.PutUint16(page[journalFixtureAreaOffset+10:], 0)
			binary.LittleEndian.PutUint16(page[journalFixtureAreaOffset+12:], 0xffff)
		}},
		{"client listed as both free and active", func(page []byte) { binary.LittleEndian.PutUint16(page[journalFixtureAreaOffset+10:], 0) }},
		{"active client links to itself", func(page []byte) { binary.LittleEndian.PutUint16(page[journalFixtureAreaOffset+0x40+18:], 0) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			log := journalFixture(journalFixtureAreaOffset)
			test.change(journalFixturePages(log)[1])
			if cleanLog(log) {
				t.Fatal("accepted an inconsistent restart-page pair")
			}
		})
	}
}
