package disklayout

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
)

func TestExpansionRawLinuxMKNTFSRehearsal(t *testing.T) {
	if os.Getenv("CLOUDOS_TEST_RAW_NTFS") != "1" {
		t.Skip("set CLOUDOS_TEST_RAW_NTFS=1 to test disposable sparse images with mkntfs and ntfsresize")
	}
	for _, sector := range []uint64{512, 4096} {
		t.Run(strconv.FormatUint(sector, 10), func(t *testing.T) {
			dir := t.TempDir()
			original := filepath.Join(dir, "source.raw")
			source, err := os.OpenFile(original, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
			if err != nil {
				t.Fatal(err)
			}
			defer source.Close()
			plan, err := PreviewWithSectorSize(128_000_000_000, 12, sector)
			if err != nil {
				t.Fatal(err)
			}
			plan.Partitions[3].SizeBytes -= 4 * gib
			capacity := plan.TotalBytes + 8*gib
			if err := source.Truncate(int64(capacity)); err != nil {
				t.Fatal(err)
			}
			ids := newGPTIDs()
			if err := writeGPT(source, plan, sector, ids); err != nil {
				t.Fatal(err)
			}
			cache := plan.Partitions[3]
			volume, err := os.OpenFile(filepath.Join(dir, "original.ntfs"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
			if err != nil {
				t.Fatal(err)
			}
			defer volume.Close()
			if err := volume.Truncate(int64(cache.SizeBytes)); err != nil {
				t.Fatal(err)
			}
			mkntfs := exec.Command("/usr/sbin/mkntfs", "--force", "--quick", "--sector-size", strconv.FormatUint(sector, 10), "--label", "WINCACHE", volume.Name())
			if output, err := mkntfs.CombinedOutput(); err != nil {
				t.Fatalf("mkntfs: %v: %s", err, output)
			}
			if err := copySparseExpansionFile(context.Background(), source, volume, int64(cache.OffsetBytes), 0, int64(cache.SizeBytes)); err != nil {
				t.Fatal(err)
			}
			marker := []byte("P3-unchanged")
			p3Start := int64(plan.Partitions[2].OffsetBytes)
			if _, err := source.WriteAt(marker, p3Start); err != nil {
				t.Fatal(err)
			}
			before, err := source.Stat()
			if err != nil {
				t.Fatal(err)
			}
			workspace := filepath.Join(dir, "rehearsal")
			result, err := RehearseRawExpansion(context.Background(), RawExpandRequest{Source: original, Workspace: workspace, SectorBytes: sector, UseAll: true})
			if err != nil {
				t.Fatal(err)
			}
			if result.Preview.Identity != ids.Identity || !result.Preview.BackupGPTAtOldEnd || result.ExpandedVolumeBytes <= result.Preview.CurrentVolumeBytes || !result.NTFSCheckRecommended {
				t.Fatalf("invalid result: %+v", result)
			}
			after, err := source.Stat()
			if err != nil || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
				t.Fatalf("source metadata changed: %v", err)
			}
			layout, err := readExpansionGPT(source, capacity, sector, ids.Identity)
			if err != nil || !layout.oldBackup || layout.partitions[3].end != result.Preview.CurrentEndLBA {
				t.Fatalf("source GPT changed: %+v %v", layout, err)
			}
			output, err := os.Open(result.Output)
			if err != nil {
				t.Fatal(err)
			}
			defer output.Close()
			preserved, err := expansionRead(output, uint64(p3Start), uint64(len(marker)))
			if err != nil || !bytes.Equal(preserved, marker) {
				t.Fatalf("P3 sentinel changed: %q, %v", preserved, err)
			}
			p4 := io.NewSectionReader(output, int64(cache.OffsetBytes), int64(result.Preview.ProposedPartitionBytes))
			serial, size, err := readExpansionNTFS(p4, sector, result.Preview.ProposedPartitionBytes)
			if err != nil || serial != result.Preview.VolumeSerial || size != result.ExpandedVolumeBytes {
				t.Fatalf("P4 readback: %s, %d, %v", serial, size, err)
			}
			if _, err := os.Stat(filepath.Join(workspace, "30-verified.json")); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(workspace, rawStagedVolumeName)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("staged NTFS file still present: %v", err)
			}
			t.Logf("ntfs %d -> %d bytes, unchanged serial %s and P3 sentinel", result.Preview.CurrentVolumeBytes, size, serial)
		})
	}
}
