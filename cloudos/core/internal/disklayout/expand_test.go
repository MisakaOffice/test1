package disklayout

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"strings"
	"testing"
)

type expansionFixture map[int64][]byte

func (fixture expansionFixture) WriteAt(data []byte, offset int64) (int, error) {
	fixture[offset] = append([]byte(nil), data...)
	return len(data), nil
}

func (fixture expansionFixture) ReadAt(data []byte, offset int64) (int, error) {
	clear(data)
	for start, block := range fixture {
		intersectionStart := max(offset, start)
		intersectionEnd := min(offset+int64(len(data)), start+int64(len(block)))
		if intersectionStart < intersectionEnd {
			copy(data[intersectionStart-offset:intersectionEnd-offset], block[intersectionStart-start:intersectionEnd-start])
		}
	}
	return len(data), nil
}

func newExpansionFixture(t *testing.T, sector uint64, tail uint64) (expansionFixture, Plan, Identity) {
	t.Helper()
	plan, err := PreviewWithSectorSize(128_000_000_000, 12, sector)
	if err != nil {
		t.Fatal(err)
	}
	plan.Partitions[3].SizeBytes -= tail
	fixture := expansionFixture{}
	ids := newGPTIDs()
	if err := writeGPT(fixture, plan, sector, ids); err != nil {
		t.Fatal(err)
	}
	return fixture, plan, ids.Identity
}

func TestExpansionPlansOnlyAdjacentTail(t *testing.T) {
	for _, sector := range []uint64{512, 4096} {
		for _, grown := range []bool{false, true} {
			t.Run(fmt.Sprintf("%d/grown=%v", sector, grown), func(t *testing.T) {
				fixture, install, identity := newExpansionFixture(t, sector, 4*gib)
				capacity := install.TotalBytes
				if grown {
					capacity += 20 * gib
				}
				layout, err := readExpansionGPT(fixture, capacity, sector, identity)
				if err != nil {
					t.Fatal(err)
				}
				preview, err := planExpansion(layout, ExpandRequest{AddGiB: 2})
				if err != nil {
					t.Fatal(err)
				}
				cache := install.Partitions[3]
				if preview.StartLBA != cache.OffsetBytes/sector || preview.CurrentPartitionBytes != cache.SizeBytes || preview.ProposedPartitionBytes != cache.SizeBytes+2*gib || preview.BackupGPTAtOldEnd != grown || preview.ApplySupported {
					t.Fatalf("unexpected preview: %+v", preview)
				}
				all, err := planExpansion(layout, ExpandRequest{UseAll: true})
				if err != nil || all.ProposedEndLBA != capacity/sector-2-gptEntryBytes/sector || all.ExpandableBytes != (all.ProposedEndLBA-all.CurrentEndLBA)*sector {
					t.Fatalf("unexpected use-all result: %+v, %v", all, err)
				}
				if _, err := planExpansion(layout, ExpandRequest{AddGiB: 30}); err == nil {
					t.Fatal("accepted growth beyond the adjacent tail")
				}
			})
		}
	}
}

func TestExpansionRejectsBadGPT(t *testing.T) {
	const sector = 512
	for _, change := range []string{"bad primary CRC", "bad backup CRC", "other valid backup entries", "conflicting new tail", "hybrid MBR", "extra partition", "overlap", "wrong identity"} {
		t.Run(change, func(t *testing.T) {
			fixture, install, identity := newExpansionFixture(t, sector, 4*gib)
			capacity := install.TotalBytes + 8*gib
			oldTail := int64(install.TotalBytes - sector)
			oldTable := oldTail - gptEntryBytes
			switch change {
			case "bad primary CRC":
				fixture[sector][56] ^= 1
			case "bad backup CRC":
				fixture[oldTail][16] ^= 1
			case "other valid backup entries":
				fixture[oldTable][3*128+48] ^= 1
				refreshExpansionCRC(fixture[oldTail], fixture[oldTable])
			case "conflicting new tail":
				fixture[int64(capacity-sector)] = append([]byte(nil), fixture[oldTail]...)
			case "hybrid MBR":
				fixture[0][462+4] = 7
			case "extra partition", "overlap":
				entries := fixture[2*sector]
				if change == "extra partition" {
					copy(entries[4*128:], entries[3*128:4*128])
				} else {
					copy(entries[3*128+32:3*128+40], entries[2*128+32:2*128+40])
				}
				copy(fixture[oldTable], entries)
				refreshExpansionCRC(fixture[sector], entries)
				refreshExpansionCRC(fixture[oldTail], entries)
			case "wrong identity":
				identity.CachePARTUUID = newGUID()
			}
			if _, err := readExpansionGPT(fixture, capacity, sector, identity); err == nil {
				t.Fatal("accepted unsafe layout")
			}
		})
	}
}

func TestWindowsProtectiveMBRForCapacity(t *testing.T) {
	fixture, install, identity := newExpansionFixture(t, 512, 0)
	binary.LittleEndian.PutUint32(fixture[0][458:], 0xffffffff)
	if _, err := readExpansionGPT(fixture, install.TotalBytes, 512, identity); err != nil {
		t.Fatal(err)
	}
	for _, variant := range []string{"hybrid", "bad start", "partial coverage"} {
		t.Run(variant, func(t *testing.T) {
			mbr := append([]byte(nil), fixture[0]...)
			switch variant {
			case "hybrid":
				mbr[466] = 7
			case "bad start":
				mbr[454] = 2
			case "partial coverage":
				binary.LittleEndian.PutUint32(mbr[458:], 1024)
			}
			if validExpansionMBR(mbr, install.TotalBytes/512-1, install.TotalBytes/512-1) {
				t.Fatal("accepted invalid protective MBR")
			}
		})
	}
}

func refreshExpansionCRC(header, entries []byte) {
	binary.LittleEndian.PutUint32(header[88:], crc32.ChecksumIEEE(entries))
	clear(header[16:20])
	binary.LittleEndian.PutUint32(header[16:], crc32.ChecksumIEEE(header[:92]))
}

func TestExpansionAtCapacityIsAReadOnlyStatus(t *testing.T) {
	fixture, install, identity := newExpansionFixture(t, 512, 0)
	install.Partitions[3].SizeBytes = install.TotalBytes - gptEntryBytes - 512 - install.Partitions[3].OffsetBytes
	if err := writeGPT(fixture, install, 512, gptIDs{Identity: identity, msr: newGUID()}); err != nil {
		t.Fatal(err)
	}
	layout, err := readExpansionGPT(fixture, install.TotalBytes, 512, identity)
	if err != nil {
		t.Fatal(err)
	}
	preview, err := planExpansion(layout, ExpandRequest{UseAll: true})
	if err != nil || preview.ExpandableBytes != 0 || preview.ProposedEndLBA != preview.CurrentEndLBA {
		t.Fatalf("want zero growth without a write plan: %+v, %v", preview, err)
	}
}

func TestExpansionReadsNTFSIdentityAndBounds(t *testing.T) {
	boot := make([]byte, 512)
	copy(boot[3:], "NTFS    ")
	binary.LittleEndian.PutUint16(boot[11:], 512)
	boot[13], boot[510], boot[511] = 8, 0x55, 0xaa
	binary.LittleEndian.PutUint64(boot[40:], 8191)
	binary.LittleEndian.PutUint64(boot[72:], 0xfedcba9876543210)
	fixture := expansionFixture{0: boot, 8191 * 512: append([]byte(nil), boot...)}
	serial, size, err := readExpansionNTFS(fixture, 512, 8192*512)
	if err != nil || serial != "fedcba9876543210" || size != 8192*512 {
		t.Fatalf("unexpected NTFS identity: %s, %d, %v", serial, size, err)
	}
	if _, _, err := readExpansionNTFS(fixture, 512, 8191*512); err == nil {
		t.Fatal("accepted an NTFS span beyond the partition")
	}
	fixture[8191*512][72] ^= 1
	if _, _, err := readExpansionNTFS(fixture, 512, 8192*512); err == nil {
		t.Fatal("accepted conflicting NTFS boot records")
	}
	if _, _, err := readExpansionNTFS(io.NewSectionReader(fixture, 0, 50), 512, 8192*512); err == nil {
		t.Fatal("accepted truncated NTFS boot sector")
	}
}

func TestExpansionRequestValidation(t *testing.T) {
	for _, request := range []ExpandRequest{
		{TargetDisk: "/dev/sda", TargetRoot: "/", UseAll: true},
		{TargetDisk: "/dev/../dev/sda", TargetRoot: "/mnt/offline", UseAll: true},
		{TargetDisk: "/dev/sda", TargetRoot: "/mnt/offline", UseAll: true, AddGiB: 1},
		{TargetDisk: "/dev/sda", TargetRoot: "/mnt/offline", AddGiB: ^uint64(0)},
	} {
		if err := validateExpandRequest(request); err == nil {
			t.Fatalf("accepted %+v", request)
		}
	}
	if err := validateExpandRequest(ExpandRequest{TargetDisk: "/dev/sda", TargetRoot: "/mnt/offline", UseAll: true}); err != nil {
		t.Fatal(err)
	}
	if err := validateExpandRequest(ExpandRequest{TargetDisk: "/dev/sda", TargetRoot: "/mnt/offline"}); err == nil || !strings.Contains(err.Error(), "--add-gib") {
		t.Fatalf("expected a helpful error for missing size: %v", err)
	}
}

func TestExpansionRequiresOfflineReadOnlyP3AndUnmountedCache(t *testing.T) {
	const target = "/mnt/offline"
	disk := blockDevice{Number: "8:0", Children: []blockDevice{{Number: "8:1"}, {Number: "8:2"}, {Number: "8:3"}, {Number: "8:4"}}}
	offline := mountEntry{ID: 2, Target: target, Number: "8:3", Root: "/", Filesystem: "ext4", VFSOptions: "ro,nodev", FSOptions: "ro"}
	sourceDevice := func(source string) (string, error) {
		if source == "/dev/cache" {
			return "8:4", nil
		}
		return "", errors.New("unresolved device")
	}
	if got, err := checkExpansionMounts([]mountEntry{{ID: 1, Target: "/", Number: "7:0"}, offline}, disk, target, sourceDevice); err != nil || got != offline {
		t.Fatalf("rejected valid maintenance mount: %+v, %v", got, err)
	}
	for _, other := range []mountEntry{
		{ID: 3, Target: "/", Number: "8:3"},
		{ID: 3, Target: "/run/live/medium", Number: "8:1"},
		{ID: 3, Target: target + "/etc", Number: "7:1"},
		{ID: 3, Target: target, Number: "7:1"},
		{ID: 3, Target: "/mnt/cache", Number: "8:4", Filesystem: "ntfs3"},
		{ID: 3, Target: "/mnt/cache", Number: "0:31", Filesystem: "fuseblk", Source: "/dev/cache"},
		{ID: 3, Target: "/mnt/cache", Number: "0:31", Filesystem: "fuseblk", Source: "/dev/unresolved"},
	} {
		if _, err := checkExpansionMounts([]mountEntry{offline, other}, disk, target, sourceDevice); err == nil {
			t.Fatalf("accepted forbidden mount: %+v", other)
		}
	}
	offline.FSOptions = "rw"
	if _, err := checkExpansionMounts([]mountEntry{offline}, disk, target, sourceDevice); err == nil {
		t.Fatal("accepted a read-only bind of a writable filesystem")
	}
}

func TestExpansionRejectsStaleKernelPartitions(t *testing.T) {
	fixture, install, identity := newExpansionFixture(t, 4096, 4*gib)
	layout, err := readExpansionGPT(fixture, install.TotalBytes, 4096, identity)
	if err != nil {
		t.Fatal(err)
	}
	disk := blockDevice{SizeBytes: install.TotalBytes, SectorBytes: 4096}
	for _, partition := range install.Partitions {
		disk.Children = append(disk.Children, blockDevice{Start512: partition.OffsetBytes / 512, SizeBytes: partition.SizeBytes})
	}
	if err := matchExpansionGeometry(disk, layout); err != nil {
		t.Fatal(err)
	}
	disk.Children[3].SizeBytes += 4096
	if err := matchExpansionGeometry(disk, layout); err == nil {
		t.Fatal("accepted stale kernel boundaries")
	}
}
