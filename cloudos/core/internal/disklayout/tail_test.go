package disklayout

import "testing"

func TestInstallReservedTailNeverStealsBootSpace(t *testing.T) {
	full, err := PreviewWithSectorSize(160*gib, 12, 4096)
	if err != nil {
		t.Fatal(err)
	}
	partial, err := PreviewWithTail(160*gib, 12, 4096, 16)
	if err != nil {
		t.Fatal(err)
	}
	if partial.TotalBytes != full.TotalBytes || partial.Partitions[3].OffsetBytes != full.Partitions[3].OffsetBytes || partial.Partitions[3].SizeBytes+16*gib != full.Partitions[3].SizeBytes || partial.CacheSharedBytes+16*gib != full.CacheSharedBytes {
		t.Fatal(partial)
	}
	for _, reserve := range []uint64{80, ^uint64(0)} {
		if _, err := PreviewWithTail(160*gib, 12, 512, reserve); err == nil {
			t.Fatal("invalid reserve accepted", reserve)
		}
	}
}
