package disklayout

import (
	"encoding/json"
	"math"
	"testing"
)

func TestPreview128GB(t *testing.T) {
	const total = 128_000_000_000
	want, err := Preview(total, 12)
	if err != nil {
		t.Fatal(err)
	}
	for _, sector := range []uint64{512, 4096} {
		plan, err := PreviewWithSectorSize(total, 12, sector)
		if err != nil || plan != want {
			t.Fatalf("sector %d: %+v, %v; want %+v", sector, plan, err, want)
		}
	}
	gotJSON, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	const wantJSON = `{"totalBytes":128000000000,"alignmentBytes":1048576,"partitions":[` +
		`{"number":1,"role":"esp","typeGuid":"c12a7328-f81f-11d2-ba4b-00a0c93ec93b","filesystem":"vfat","offsetBytes":1048576,"sizeBytes":536870912},` +
		`{"number":2,"role":"msr","typeGuid":"e3c9e316-0b5c-4db8-817d-f92df00215ae","filesystem":"","offsetBytes":537919488,"sizeBytes":16777216},` +
		`{"number":3,"role":"cloudos","typeGuid":"0fc63daf-8483-4772-8e79-3d69d8477de4","filesystem":"ext4","offsetBytes":554696704,"sizeBytes":12884901888},` +
		`{"number":4,"role":"wincache","typeGuid":"ebd0a0a2-b9e5-4433-87c0-68b6b72699c7","filesystem":"ntfs","offsetBytes":13439598592,"sizeBytes":114559025152}],` +
		`"cloudRootReserveBytes":12884901888,"cloudRepositoryBytes":0,"cacheSystemReserveBytes":94489280512,"cacheSharedBytes":20069744640}`
	if string(gotJSON) != wantJSON {
		t.Fatalf("plan JSON = %s; want %s", gotJSON, wantJSON)
	}
}

func TestPreviewProtectsRootAndCacheSeparately(t *testing.T) {
	const exactMinimum = 100<<30 + 530<<20
	exact, err := Preview(exactMinimum, 12)
	if err != nil || exact.CacheSharedBytes != 0 {
		t.Fatalf("exact minimum: plan = %+v, error = %v", exact, err)
	}
	if _, err := Preview(exactMinimum-512, 12); err == nil {
		t.Fatal("accepted disk one sector below minimum")
	}
	large, err := Preview(512_000_000_000, 96)
	if err != nil {
		t.Fatal(err)
	}
	if large.CloudRepositoryBytes != 84<<30 || large.CacheSharedBytes != large.Partitions[3].SizeBytes-(88<<30) {
		t.Fatalf("incorrect protected budgets: %+v", large)
	}
}

func TestPreviewRejectsInvalidGeometry(t *testing.T) {
	for _, test := range []struct {
		name                  string
		total, cloud, logical uint64
	}{
		{"zero-disk", 0, 12, 512},
		{"below-gpt-headroom", 4096, 12, 4096},
		{"unaligned-512", 128_000_000_001, 12, 512},
		{"unaligned-4096", 128_000_000_512, 12, 4096},
		{"unknown-sector-size", 128_000_000_000, 12, 2048},
		{"zero-root", 128_000_000_000, 0, 512},
		{"below-root-reserve", 128_000_000_000, 11, 512},
		{"root-consumes-cache", 128_000_000_000, 40, 512},
		{"above-multiply-range", 128_000_000_000, math.MaxUint64, 512},
		{"sum-outside-disk", math.MaxUint64 - 511, math.MaxUint64 >> 30, 512},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := PreviewWithSectorSize(test.total, test.cloud, test.logical); err == nil {
				t.Fatal("accepted invalid geometry")
			}
		})
	}
}
