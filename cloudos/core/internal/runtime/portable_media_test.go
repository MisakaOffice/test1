package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
)

const testPortableName = "Windows.cloudos.qcow2"
const testPortableIndex = "Windows.cloudos.index"

type portableTestVolume string

func (volume portableTestVolume) Close() error { return nil }

func (volume portableTestVolume) openDirectory(string) (*os.File, error) {
	return os.Open(string(volume))
}

func (volume portableTestVolume) inspectChild(_ *os.File, name string) (os.FileInfo, error) {
	return os.Lstat(filepath.Join(string(volume), name))
}

func (volume portableTestVolume) openImage(name string) (*os.File, error) {
	return os.Open(filepath.Join(string(volume), name))
}

func portableTestOps() portableOutputOps {
	return portableOutputOps{
		available: func(string) (uint64, error) { return 1 << 40, nil },
		publish:   os.Link,
		sync:      func() error { return nil },
		recheck:   func() error { return nil },
	}
}

func TestPortableFATOutputPublishesActualFormat(t *testing.T) {
	for _, test := range []struct {
		name, payload, published string
		maximum                  int64
		local                    bool
	}{
		{"small direct", "12345678", testPortableName, 8, false},
		{"small after compression", "12345678", testPortableName, 16, true},
		{"split", "123456789", testPortableIndex, 16, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			volume, local := t.TempDir(), t.TempDir()
			ctx := t.Context()
			if err := writePortableOutput(ctx, volume, local, testPortableName, test.maximum, 8, 4, portableTestOps(), func(destination string) error {
				if _, err := os.Lstat(destination); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("callback destination exists: %v", err)
				}
				base := volume
				if test.local {
					base = local
				}
				if filepath.Dir(filepath.Dir(destination)) != base {
					t.Fatalf("unexpected callback destination %s", destination)
				}
				return os.WriteFile(destination, []byte(test.payload), 0600)
			}); err != nil {
				t.Fatal(err)
			}
			files, err := listPortableVolume(ctx, portableTestVolume(volume))
			if want := []PortableFile{{Name: test.published, SizeBytes: int64(len(test.payload))}}; err != nil || !reflect.DeepEqual(files, want) {
				t.Fatalf("listing = %+v, %v; want %+v", files, err, want)
			}
			if test.published == testPortableIndex {
				index := readPortableTestIndex(t, volume)
				if !index.Committed || len(index.Parts) != 3 || index.Parts[0].SizeBytes != 4 || index.Parts[2].SizeBytes != 1 {
					t.Fatalf("unexpected commit index: %+v", index)
				}
			}
			if err := usePortableInput(ctx, portableTestVolume(volume), test.published, func(reader io.ReaderAt, size int64) error {
				if size != int64(len(test.payload)) {
					t.Fatalf("input size = %d", size)
				}
				out := make([]byte, 6)
				if count, err := reader.ReadAt(out, 3); err != nil && !errors.Is(err, io.EOF) || string(out[:count]) != test.payload[3:] {
					t.Fatalf("cross-part read = %q, %d, %v", out, count, err)
				}
				out = make([]byte, 4)
				if count, err := reader.ReadAt(out, size-1); count != 1 || !errors.Is(err, io.EOF) || out[0] != test.payload[len(test.payload)-1] {
					t.Fatalf("EOF read = %q, %d, %v", out, count, err)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if entries, err := os.ReadDir(local); err != nil || len(entries) != 0 {
				t.Fatalf("local staging was not cleaned up: %v, %v", entries, err)
			}
		})
	}
}

func readPortableTestIndex(t *testing.T, volume string) portableIndex {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(volume, testPortableIndex))
	if err != nil {
		t.Fatal(err)
	}
	var index portableIndex
	if err := json.Unmarshal(data, &index); err != nil {
		t.Fatal(err)
	}
	return index
}

func TestPortableInputRejectsUncommittedOrCorruptSplitBeforeCallback(t *testing.T) {
	for _, failure := range []string{"no commit", "missing part", "reordered", "traversal", "corrupt part", "wrong total hash", "duplicate field"} {
		t.Run(failure, func(t *testing.T) {
			volume := t.TempDir()
			if err := writePortableOutput(t.Context(), volume, t.TempDir(), testPortableName, 16, 8, 4, portableTestOps(), func(destination string) error {
				return os.WriteFile(destination, []byte("123456789"), 0600)
			}); err != nil {
				t.Fatal(err)
			}
			index := readPortableTestIndex(t, volume)
			part := filepath.Join(volume, index.Parts[0].Name)
			switch failure {
			case "no commit":
				index.Committed = false
			case "missing part":
				if err := os.Remove(part); err != nil {
					t.Fatal(err)
				}
			case "reordered":
				index.Parts[0], index.Parts[1] = index.Parts[1], index.Parts[0]
			case "traversal":
				index.Parts[0].Name = "../secret"
			case "corrupt part":
				if err := os.WriteFile(part, []byte("XXXX"), 0600); err != nil {
					t.Fatal(err)
				}
			case "wrong total hash":
				index.SHA256 = strings.Repeat("0", 64)
			}
			data, err := json.Marshal(index)
			if err != nil {
				t.Fatal(err)
			}
			if failure == "duplicate field" {
				data = append(data[:len(data)-1], []byte(`,"committed":true}`)...)
			}
			if err := os.WriteFile(filepath.Join(volume, testPortableIndex), data, 0600); err != nil {
				t.Fatal(err)
			}
			if err := usePortableInput(t.Context(), portableTestVolume(volume), testPortableIndex, func(io.ReaderAt, int64) error {
				t.Fatal("callback received an invalid split")
				return nil
			}); err == nil {
				t.Fatal("invalid split was accepted")
			}
		})
	}
}

func TestPortableOutputPreflightsSpaceBeforeCallback(t *testing.T) {
	for _, test := range []struct {
		name  string
		local bool
	}{
		{"volume", false}, {"local scratch", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			volume, local := t.TempDir(), t.TempDir()
			ops := portableTestOps()
			ops.available = func(path string) (uint64, error) {
				if test.local == (path == local) {
					return 15, nil
				}
				return 1 << 40, nil
			}
			var code *Error
			err := writePortableOutput(t.Context(), volume, local, testPortableName, 16, 8, 4, ops, func(string) error {
				t.Fatal("callback ran before space preflight")
				return nil
			})
			if !errors.As(err, &code) || code.Code != "insufficient-space" || !strings.Contains(err.Error(), "缺少") ||
				!strings.Contains(err.Error(), "NTFS") || !strings.Contains(err.Error(), "exFAT") {
				t.Fatalf("expected insufficient-space, got %v", err)
			}
		})
	}
}

func TestPortableOutputDoesNotCommitOnFailureOrReplaceAConcurrentFile(t *testing.T) {
	for _, failure := range []string{"callback", "oversize", "removed", "canceled", "collision", "part sync", "index sync"} {
		t.Run(failure, func(t *testing.T) {
			volume, local := t.TempDir(), t.TempDir()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			ops := portableTestOps()
			var writing bool
			fixtureErr := errors.New(failure)
			ops.recheck = func() error {
				if writing && failure == "removed" {
					return fixtureErr
				}
				return nil
			}
			ops.sync = func() error {
				if failure == "part sync" {
					if _, err := os.Stat(filepath.Join(volume, testPortableIndex)); !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("index already visible at first sync: %v", err)
					}
					return fixtureErr
				}
				if failure == "index sync" {
					if _, err := os.Stat(filepath.Join(volume, testPortableIndex)); err == nil {
						return fixtureErr
					}
				}
				return nil
			}
			err := writePortableOutput(ctx, volume, local, testPortableName, 16, 8, 4, ops, func(destination string) error {
				writing = true
				payload := []byte("123456789")
				switch failure {
				case "oversize":
					payload = bytes.Repeat(payload, 2)
				case "canceled":
					cancel()
				case "collision":
					if err := os.WriteFile(filepath.Join(volume, testPortableIndex), []byte("preexisting"), 0600); err != nil {
						return err
					}
				}
				if err := os.WriteFile(destination, payload, 0600); err != nil {
					return err
				}
				if failure == "callback" {
					return fixtureErr
				}
				return nil
			})
			if err == nil {
				t.Fatal("export unexpectedly committed")
			}
			entries, err := os.ReadDir(volume)
			if failure == "collision" {
				if data, err := os.ReadFile(filepath.Join(volume, testPortableIndex)); err != nil || string(data) != "preexisting" {
					t.Fatalf("existing file was replaced: %q, %v", data, err)
				}
				if len(entries) == 1 && entries[0].Name() == testPortableIndex {
					entries = nil
				}
			}
			if err != nil || len(entries) != 0 {
				t.Fatalf("export left unexpected files: %v, %v", entries, err)
			}
		})
	}
}

func TestPortableOutputReportsMidTransferDiskFull(t *testing.T) {
	volume, local := t.TempDir(), t.TempDir()
	ops := portableTestOps()
	var started bool
	ops.available = func(path string) (uint64, error) {
		if started && path == local {
			return portableScratchReserve + 10, nil
		}
		return 1 << 40, nil
	}
	err := writePortableOutput(t.Context(), volume, local, testPortableName, 16, 8, 4, ops, func(string) error {
		started = true
		return errors.New("qemu-img: No space left on device")
	})
	var result *Error
	if !errors.As(err, &result) || result.Code != "insufficient-space" || !strings.Contains(err.Error(), "缺少 6 字节") || !strings.Contains(err.Error(), "NTFS 或 exFAT") {
		t.Fatalf("did not report actual local shortfall after encoder failure: %v", err)
	}
	ops = portableTestOps()
	err = writePortableOutput(t.Context(), volume, local, testPortableName, 16, 8, 4, ops, func(string) error {
		return syscall.ENOSPC
	})
	if !strings.Contains(err.Error(), "NTFS 或 exFAT") {
		t.Fatalf("local disk full did not recommend another filesystem: %v", err)
	}
}

func TestPortablePublicArgumentsAndWireFields(t *testing.T) {
	ctx := t.Context()
	const id = "media-" + "1111111111111111111111111111111111111111111111111111111111111111"
	for _, name := range []string{"../file.cloudos.qcow2", "nested/file.cloudos.qcow2", "C:file.cloudos.qcow2", "NUL.cloudos.qcow2", "ordinary.qcow2"} {
		if err := WithPortableInput(ctx, id, name, func(io.ReaderAt, int64) error { return nil }); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("unsafe input %q: %v", name, err)
		}
		if err := WithPortablePreviewInput(ctx, id, name, func(io.ReaderAt, int64) error { return nil }); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("unsafe preview %q: %v", name, err)
		}
		if err := WithPortableOutput(ctx, id, name, 1024, func(string) error { return nil }); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("unsafe output %q: %v", name, err)
		}
	}
	if _, err := ListPortableFiles(ctx, "/dev/sdb1"); !errors.Is(err, ErrInvalidArgument) {
		t.Errorf("invalid device ID: %v", err)
	}
	data, err := json.Marshal(PortableFile{Name: testPortableName, SizeBytes: 9})
	if err != nil || string(data) != `{"name":"Windows.cloudos.qcow2","sizeBytes":9}` {
		t.Fatalf("unexpected file JSON: %s, %v", data, err)
	}
}

func TestPortablePreviewOpensEveryPartWithoutHashingItsContents(t *testing.T) {
	volume := t.TempDir()
	ctx := t.Context()
	if err := writePortableOutput(ctx, volume, t.TempDir(), testPortableName, 16, 8, 4, portableTestOps(), func(destination string) error {
		return os.WriteFile(destination, []byte("123456789"), 0600)
	}); err != nil {
		t.Fatal(err)
	}
	index := readPortableTestIndex(t, volume)
	last := filepath.Join(volume, index.Parts[2].Name)
	if err := os.WriteFile(last, []byte("X"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := usePortablePreviewInput(ctx, portableTestVolume(volume), testPortableIndex, func(reader io.ReaderAt, size int64) error {
		out := make([]byte, 2)
		if _, err := reader.ReadAt(out, 3); err != nil || string(out) != "45" || size != 9 {
			t.Fatalf("preview read = %q, size %d, err %v", out, size, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	never := func(io.ReaderAt, int64) error {
		t.Fatal("ineligible parts reached the callback")
		return nil
	}
	if err := usePortableInput(ctx, portableTestVolume(volume), testPortableIndex, never); err == nil {
		t.Fatal("import accepted inconsistent hashes")
	}
	if err := os.WriteFile(last, []byte("longer"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := usePortablePreviewInput(ctx, portableTestVolume(volume), testPortableIndex, never); err == nil {
		t.Fatal("preview accepted a part with the wrong length")
	}
	if err := os.Remove(last); err != nil {
		t.Fatal(err)
	}
	if err := usePortablePreviewInput(ctx, portableTestVolume(volume), testPortableIndex, never); err == nil {
		t.Fatal("preview accepted a missing part")
	}
}
