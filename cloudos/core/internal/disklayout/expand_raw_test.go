package disklayout

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
)

func TestExpansionRawRewritesOnlyCacheBoundary(t *testing.T) {
	for _, sector := range []uint64{512, 4096} {
		fixture, installed, identity := newExpansionFixture(t, sector, 4*gib)
		capacity := installed.TotalBytes + 8*gib
		oldTail := int64(installed.TotalBytes - sector - gptEntryBytes)
		entries := fixture[int64(2*sector)]
		entries[3*128+48] = 0x80
		copy(fixture[oldTail], entries)
		refreshExpansionCRC(fixture[int64(sector)], entries)
		refreshExpansionCRC(fixture[int64(installed.TotalBytes-sector)], entries)
		layout, err := readExpansionGPT(fixture, capacity, sector, identity)
		if err != nil {
			t.Fatal(err)
		}
		wantedEnd := layout.partitions[3].end + gib/sector
		expected := bytes.Clone(entries)
		binary.LittleEndian.PutUint64(expected[3*128+40:], wantedEnd)
		if err := writeExpansionGPT(fixture, layout, wantedEnd, identity); err != nil {
			t.Fatal(err)
		}
		result, err := readExpansionGPT(fixture, capacity, sector, identity)
		if err != nil || result.oldBackup || result.partitions[3].end != wantedEnd || !bytes.Equal(fixture[int64(2*sector)], expected) {
			t.Fatalf("unexpected raw GPT after write: %+v, %v", result, err)
		}
		if !zeroExpansionBytes(fixture[oldTail]) || !zeroExpansionBytes(fixture[int64(installed.TotalBytes-sector)]) {
			t.Fatal("obsolete GPT was not cleared")
		}
	}
}

func TestExpansionRawTransactionsNeverPublishFailedStages(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("transaction publication requires Linux directory fsync")
	}
	for _, failure := range []string{"", "gpt", "ntfs", "readback"} {
		t.Run("failure="+failure, func(t *testing.T) {
			rootPath := t.TempDir()
			work, err := os.OpenRoot(rootPath)
			if err != nil {
				t.Fatal(err)
			}
			defer work.Close()
			var calls []string
			phase := func(name string) func(*os.File, *os.File) error {
				return func(disk, _ *os.File) error {
					calls = append(calls, name)
					if name == failure {
						return errors.New("interrupted")
					}
					if name == "gpt" {
						_, err := disk.WriteAt([]byte("fixture"), 0)
						return err
					}
					return nil
				}
			}
			err = runRawExpansionTransaction(context.Background(), work, &RawExpandResult{}, phase("gpt"), phase("ntfs"), phase("readback"))
			if failure == "" {
				if err != nil || !reflect.DeepEqual(calls, []string{"gpt", "ntfs", "readback"}) {
					t.Fatalf("calls=%v, err=%v", calls, err)
				}
				if data, err := work.ReadFile(rawExpandedName); err != nil || string(data) != "fixture" {
					t.Fatalf("published=%q, err=%v", data, err)
				}
			} else if err == nil || calls[len(calls)-1] != failure {
				t.Fatalf("calls=%v, err=%v", calls, err)
			} else if _, err := work.Lstat(rawExpandedName); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("failed stage published an output: %v", err)
			}
			if _, err := work.Stat("00-intent.json"); err != nil {
				t.Fatal(err)
			}
			if _, err := work.Stat("30-verified.json"); (err == nil) != (failure == "") {
				t.Fatalf("verification receipt state does not match outcome: %v", err)
			}
		})
	}
}

func TestExpansionRawRejectsDevicePathsAndPublishesNoOverwrite(t *testing.T) {
	for _, name := range []string{"/dev/sda.raw", "/proc/self/fd/3.raw", "/sys/node.raw", "/devil/../dev/disk.raw", "disk.raw"} {
		if validRawExpansionPath(name) {
			t.Fatalf("unsafe path accepted: %q", name)
		}
	}
	work, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer work.Close()
	if err := work.WriteFile(rawExpandedName, []byte("existing"), 0600); err != nil {
		t.Fatal(err)
	}
	noop := func(*os.File, *os.File) error { return nil }
	if err := runRawExpansionTransaction(context.Background(), work, &RawExpandResult{}, noop, noop, noop); err == nil {
		t.Fatal("existing output accepted")
	}
	if data, err := work.ReadFile(rawExpandedName); err != nil || string(data) != "existing" {
		t.Fatalf("existing output overwritten: %q, %v", data, err)
	}
}

func TestExpansionRawSparseCopyClearsOverwrittenHoles(t *testing.T) {
	destination, err := os.Create(filepath.Join(t.TempDir(), "destination"))
	if err != nil {
		t.Fatal(err)
	}
	defer destination.Close()
	if _, err := destination.Write(bytes.Repeat([]byte{0xff}, 4096)); err != nil {
		t.Fatal(err)
	}
	reader := bytes.NewReader(make([]byte, 2048))
	if err := copyExpansionRange(context.Background(), destination, reader, 1024, 0, 2048, false); err != nil {
		t.Fatal(err)
	}
	if _, err := destination.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(destination)
	if err != nil || !zeroExpansionBytes(data[1024:3072]) || data[1023] != 0xff || data[3072] != 0xff {
		t.Fatalf("copy touched wrong bytes: %v", err)
	}
}
