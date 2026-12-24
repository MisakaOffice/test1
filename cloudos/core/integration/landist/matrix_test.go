package landist

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"

	"clouddesktop/cloudos/core/internal/distchunk"
	"clouddesktop/cloudos/core/internal/imagerelease"
)

type fixtureImage struct {
	manifest distchunk.Manifest
	source   *distchunk.Source
	history  imagerelease.History
	base     string
	child    string
}

func TestSyntheticReleaseMatrix(t *testing.T) {
	images := fixtureImages(t)
	target := images[4]
	for slot, scenario := range []struct {
		name     string
		relation imagerelease.Relation
		behind   uint64
	}{{"empty", imagerelease.Unknown, 0}, {"V0-only", imagerelease.Unknown, 0}, {"r1", imagerelease.Behind, 2},
		{"r2", imagerelease.Behind, 1}, {"synced", imagerelease.Same, 0}} {
		t.Run(scenario.name, func(t *testing.T) {
			current := images[slot]
			if got := imagerelease.Compare(current.history, target.history); got.Relation != scenario.relation || got.Distance != scenario.behind {
				t.Fatalf("release comparison = %+v, want %+v", got, scenario)
			}
			delta := deltaFor(t, target, current)
			baseBytes := missingV0Bytes(target.manifest, delta)
			if (slot == 0) != (baseBytes > 0) || (slot == 4) != (delta.DownloadBytes == 0) || (slot > 0 && delta.ReuseBytes <= 0) {
				t.Fatalf("unexpected image delta: V0 payload=%d; %+v", baseBytes, delta)
			}
			if (slot == 2 || slot == 3) && delta.DownloadBytes >= target.manifest.Sections[1].Size {
				t.Fatalf("synthetic delta is no smaller than the entire V1: %+v", delta)
			}
			t.Logf("synthetic %s: behind=%d download=%d v0_download=%d reused=%d zero=%d", scenario.name, scenario.behind,
				delta.DownloadBytes, baseBytes, delta.ReuseBytes, delta.ZeroBytes)
		})
	}
	localFork, err := images[2].history.Append(distchunk.Sum([]byte("local fork")).String())
	if err != nil || imagerelease.Compare(localFork, target.history).Relation != imagerelease.Conflict {
		t.Fatalf("fork accepted: %v", err)
	}
	if got := imagerelease.Compare(target.history, images[2].history); got.Relation != imagerelease.Ahead || got.Distance != 2 {
		t.Fatalf("downgrade accepted: %+v", got)
	}
}

func fixtureImages(t *testing.T) [5]fixtureImage {
	t.Helper()
	paths := newFixture(t)
	var images [5]fixtureImage
	base, err := os.ReadFile(paths.base)
	if err != nil {
		t.Fatal(err)
	}
	section := func(name distchunk.SectionName, contents []byte) distchunk.SectionSource {
		return distchunk.SectionSource{Name: name, Size: int64(len(contents)), Reader: bytes.NewReader(contents)}
	}
	var history imagerelease.History
	for slot, path := range append([]string{""}, paths.revisions[:]...) {
		inputs := []distchunk.SectionSource{section(distchunk.V0, base)}
		if path != "" {
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			inputs = append(inputs, section(distchunk.V1, data))
			if slot == 1 {
				history, err = imagerelease.New("landist-fixture", distchunk.Sum(base).String(), "d15d15d15d15d15d15d15d15d15d15d1", distchunk.Sum(data).String())
			} else {
				history, err = history.Append(distchunk.Sum(data).String())
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		manifest, err := distchunk.BuildManifestContext(t.Context(), inputs...)
		if err != nil {
			t.Fatal(err)
		}
		source, err := distchunk.NewSource(manifest, manifest.Root(), inputs...)
		if err != nil {
			t.Fatal(err)
		}
		images[slot+1] = fixtureImage{manifest, source, history, paths.base, path}
	}
	return images
}

func deltaFor(t *testing.T, target, current fixtureImage) distchunk.Delta {
	t.Helper()
	var local []distchunk.Manifest
	if current.source != nil {
		local = append(local, current.manifest)
	}
	delta, err := target.manifest.Delta(local...)
	if err != nil {
		t.Fatal(err)
	}
	return delta
}

func missingV0Bytes(manifest distchunk.Manifest, delta distchunk.Delta) int64 {
	base := make(map[distchunk.Block]bool)
	for _, chunk := range manifest.Sections[0].Chunks {
		base[chunk.Block] = true
	}
	var count int64
	for _, block := range delta.Missing {
		if base[block] {
			count += block.Length
		}
	}
	return count
}

func fixtureManifest(t *testing.T, target fixtureImage) []byte {
	t.Helper()
	body, err := json.Marshal(struct {
		Manifest distchunk.Manifest   `json:"fixtureManifest"`
		History  imagerelease.History `json:"fixtureHistory"`
	}{target.manifest, target.history})
	if err != nil {
		t.Fatal(err)
	}
	return body
}
