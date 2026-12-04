package desktopvolume

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"slices"
	"testing"
)

type volumeProgressEvent struct {
	phase       string
	done, total int64
}

func TestSnapshotRestoreProgressCountsLogicalBytes(t *testing.T) {
	const size = 3 << 20
	raw := ntfsSnapshotFixture(size)
	var image bytes.Buffer
	if err := captureRaw(t.Context(), &image, bytes.NewReader(raw), size, nil, nil); err != nil {
		t.Fatal(err)
	}
	identity, err := readNTFS(bytes.NewReader(raw), size, 512)
	if err != nil {
		t.Fatal(err)
	}
	target := &observedVolume{data: bytes.Clone(raw)}
	var events []volumeProgressEvent
	progress := restoreProgress(func(phase string, done, total int64) {
		events = append(events, volumeProgressEvent{phase, done, total})
	})
	digest, err := validateSnapshotObserved(t.Context(), bytes.NewReader(image.Bytes()), fmt.Sprintf("%x", sha256.Sum256(image.Bytes())), identity, progress.forPhase("validate"))
	if err != nil || digest != sha256.Sum256(raw) {
		t.Fatalf("invalid validation: %x, %v", digest, err)
	}
	progress.finishPhase("validate", size)
	if err := applySnapshot(t.Context(), progress.track("apply", newRestoreWriter(target, size), size), bytes.NewReader(image.Bytes()), size, digest); err != nil {
		t.Fatal(err)
	}
	progress.finishPhase("apply", size)
	if len(target.writes) != 0 {
		t.Fatalf("unchanged target was written: %v", target.writes)
	}
	var want []volumeProgressEvent
	for _, phase := range []string{"validate", "apply"} {
		for done := int64(0); done <= size; done += 1 << 20 {
			want = append(want, volumeProgressEvent{phase, done, size})
		}
	}
	if !slices.Equal(events, want) {
		t.Fatalf("progress counts logical volume bytes (gzip %d bytes): got %v, want %v", image.Len(), events, want)
	}
}

func TestSnapshotRestoreProgressDoesNotCompleteBadGzipOrDigest(t *testing.T) {
	const size = 3 << 20
	raw := ntfsSnapshotFixture(size)
	var image bytes.Buffer
	if err := captureRaw(t.Context(), &image, bytes.NewReader(raw), size, nil, nil); err != nil {
		t.Fatal(err)
	}
	identity, err := readNTFS(bytes.NewReader(raw), size, 512)
	if err != nil {
		t.Fatal(err)
	}
	badTrailer := bytes.Clone(image.Bytes())
	badTrailer[len(badTrailer)-8] ^= 1
	for _, test := range []struct {
		name string
		run  func(func(int64, int64)) error
	}{
		{"validate gzip trailer", func(report func(int64, int64)) error {
			_, err := validateSnapshotObserved(t.Context(), bytes.NewReader(badTrailer), fmt.Sprintf("%x", sha256.Sum256(badTrailer)), identity, report)
			return err
		}},
		{"validate compressed digest", func(report func(int64, int64)) error {
			_, err := validateSnapshotObserved(t.Context(), bytes.NewReader(image.Bytes()), fmt.Sprintf("%064x", 0), identity, report)
			return err
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			var events []int64
			err := test.run(func(done, total int64) {
				if total != size || done >= total {
					t.Fatalf("reported completion or incorrect volume size: %d/%d", done, total)
				}
				events = append(events, done)
			})
			if err == nil || !slices.Equal(events, []int64{0, 1 << 20, 2 << 20}) {
				t.Fatalf("expected failure after partial stream progress, got %v, %v", err, events)
			}
		})
	}
}

func TestRestoreApplyProgressDoesNotCompleteBadRawDigest(t *testing.T) {
	const size = 3 << 20
	raw := ntfsSnapshotFixture(size)
	var image bytes.Buffer
	if err := captureRaw(t.Context(), &image, bytes.NewReader(raw), size, nil, nil); err != nil {
		t.Fatal(err)
	}
	var events []volumeProgressEvent
	progress := restoreProgress(func(phase string, done, total int64) {
		events = append(events, volumeProgressEvent{phase, done, total})
	})
	if err := applySnapshot(t.Context(), progress.track("apply", io.Discard, size), bytes.NewReader(image.Bytes()), size, [32]byte{}); err == nil {
		t.Fatal("accepted a bad raw digest")
	}
	want := []volumeProgressEvent{{"apply", 0, size}, {"apply", 1 << 20, size}, {"apply", 2 << 20, size}}
	if !slices.Equal(events, want) {
		t.Fatalf("progress %v, want %v", events, want)
	}
}

func TestRestoreReadbackProgressRequiresFlushDigestAndOfflineProbe(t *testing.T) {
	const size = 3 << 20
	raw := ntfsSnapshotFixture(size)
	digest := sha256.Sum256(raw)
	fixtureErr := errors.New("fixture I/O failure")
	for _, failure := range []string{"", "flush", "digest", "offline"} {
		t.Run("failure="+failure, func(t *testing.T) {
			data := bytes.Clone(raw)
			if failure == "digest" {
				data[size-1] ^= 1
			}
			var events []volumeProgressEvent
			flushed, probed := false, false
			progress := restoreProgress(func(phase string, done, total int64) {
				if phase == "flush" && (total != 1 || (done == 1) != flushed) ||
					phase == "readback" && (!flushed || total != size || (done == total) != probed) {
					t.Fatalf("progress ahead of actual operation: %s %d/%d", phase, done, total)
				}
				events = append(events, volumeProgressEvent{phase, done, total})
			})
			err := finishRestore(t.Context(), bytes.NewReader(data), size, digest, progress, func() error {
				if failure == "flush" {
					return fixtureErr
				}
				flushed = true
				return nil
			}, func() error {
				probed = true
				if failure == "offline" {
					return fixtureErr
				}
				return nil
			})
			want := []volumeProgressEvent{{"flush", 0, 1}}
			if failure != "flush" {
				want = append(want, volumeProgressEvent{"flush", 1, 1}, volumeProgressEvent{"readback", 0, size}, volumeProgressEvent{"readback", 1 << 20, size}, volumeProgressEvent{"readback", 2 << 20, size})
			}
			if failure == "" {
				want = append(want, volumeProgressEvent{"readback", size, size})
			}
			if (err == nil) != (failure == "") || !slices.Equal(events, want) || probed != (failure == "" || failure == "offline") {
				t.Fatalf("err=%v, probed=%t, progress=%v, want %v", err, probed, events, want)
			}
		})
	}
}
