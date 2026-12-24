package desktopvolume

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"slices"
	"testing"
)

type restoreSpan struct{ offset, length int64 }

type observedVolume struct {
	data      []byte
	writes    []restoreSpan
	readErr   error
	readLess  bool
	writeLess bool
}

func (volume *observedVolume) ReadAt(data []byte, offset int64) (int, error) {
	if volume.readErr != nil {
		return 0, volume.readErr
	}
	if volume.readLess {
		return copy(data[:len(data)-1], volume.data[offset:]), nil
	}
	return bytes.NewReader(volume.data).ReadAt(data, offset)
}

func (volume *observedVolume) WriteAt(data []byte, offset int64) (int, error) {
	if volume.writeLess {
		data = data[:len(data)-1]
	}
	count := copy(volume.data[offset:], data)
	volume.writes = append(volume.writes, restoreSpan{offset, int64(count)})
	return count, nil
}

func TestRestoreWritesOnlyBlocksDifferentFromSnapshot(t *testing.T) {
	const grain = 64 << 10
	baseline := bytes.Repeat([]byte{0x55}, 32*grain+512)
	clear(baseline[2*grain : 4*grain])
	var compressed bytes.Buffer
	encoder := gzip.NewWriter(&compressed)
	if _, err := encoder.Write(baseline); err != nil {
		t.Fatal(err)
	}
	if err := encoder.Close(); err != nil {
		t.Fatal(err)
	}
	for _, changed := range []bool{false, true} {
		target := &observedVolume{data: bytes.Clone(baseline)}
		var want []restoreSpan
		if changed {
			target.data[2*grain+17], target.data[3*grain+91] = 1, 1
			target.data[14*grain], target.data[len(baseline)-1] = 0, 0
			want = []restoreSpan{{2 * grain, 2 * grain}, {14 * grain, grain}, {32 * grain, 512}}
		}
		err := applySnapshot(t.Context(), newRestoreWriter(target, int64(len(baseline))), bytes.NewReader(compressed.Bytes()), int64(len(baseline)), sha256.Sum256(baseline))
		if err != nil || !bytes.Equal(target.data, baseline) || !slices.Equal(target.writes, want) {
			t.Errorf("changed=%t writes=%v want=%v, identical=%t, err=%v", changed, target.writes, want, bytes.Equal(target.data, baseline), err)
		}
	}
}

func TestRestoreDoesNotTreatReadFailuresAsMatchingData(t *testing.T) {
	failure := errors.New("unreadable C: block")
	for _, input := range []struct {
		target *observedVolume
		want   error
	}{{&observedVolume{data: make([]byte, 512), readErr: failure}, failure}, {&observedVolume{data: make([]byte, 512), readLess: true}, io.ErrUnexpectedEOF}} {
		written, err := newRestoreWriter(input.target, 512).Write(make([]byte, 512))
		if written != 0 || !errors.Is(err, input.want) || len(input.target.writes) != 0 {
			t.Errorf("write after failed comparison: written=%d err=%v writes=%v", written, err, input.target.writes)
		}
	}
}

func TestRestoreRejectsOverrunAndShortWrites(t *testing.T) {
	target := &observedVolume{data: make([]byte, 512), writeLess: true}
	writer := newRestoreWriter(target, 512)
	if written, err := writer.Write(make([]byte, 513)); err == nil || written != 0 || len(target.writes) != 0 {
		t.Fatalf("accepted data past C: boundary: %d %v %v", written, err, target.writes)
	}
	if written, err := writer.Write(bytes.Repeat([]byte{1}, 512)); !errors.Is(err, io.ErrShortWrite) || written != 511 {
		t.Fatalf("lost short write: %d %v", written, err)
	}
}

func TestRestoreAcrossCallsKeepsTheRegisteredBoundary(t *testing.T) {
	baseline := bytes.Repeat([]byte{0x95}, (2<<20)+17)
	previous := bytes.Clone(baseline)
	for _, location := range []int{7, 8, 31, 32, 1 << 20, len(previous) - 1} {
		previous[location] = 0
	}
	file, err := os.CreateTemp(t.TempDir(), "working-volume-")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	sentinel := []byte("outside the enrolled partition")
	if _, err := file.Write(append(previous, sentinel...)); err != nil {
		t.Fatal(err)
	}
	writer := newRestoreWriter(file, int64(len(baseline)))
	for _, part := range [][]byte{nil, baseline[:8], baseline[8:32], baseline[32:]} {
		if count, err := writer.Write(part); err != nil || count != len(part) {
			t.Fatalf("restore %d bytes: count=%d err=%v", len(part), count, err)
		}
	}
	if count, err := writer.Write([]byte{0}); count != 0 || err == nil {
		t.Fatalf("write after end of volume: %d %v", count, err)
	}
	disk, err := os.ReadFile(file.Name())
	if err != nil || !bytes.Equal(disk, append(baseline, sentinel...)) {
		t.Fatalf("disk readback differs from baseline or adjacent data: %v", err)
	}
}
