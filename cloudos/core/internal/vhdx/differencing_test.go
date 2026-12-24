package vhdx

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"slices"
	"syscall"
	"testing"

	metadata "clouddesktop/shared/vhdx"
)

func testDifferencingOptions(t *testing.T) CreateOptions {
	t.Helper()
	linkage, err := NewGUID()
	if err != nil {
		t.Fatal(err)
	}
	return CreateOptions{VirtualDiskSize: 3*MiB + 512, BlockSize: MiB, Parent: &ParentSpec{DataWriteGUID: linkage, RelativePath: `.\base.vhdx`}}
}

func TestWriteDifferencingPayloadZeroInheritanceAndTail(t *testing.T) {
	file, err := os.CreateTemp(t.TempDir(), "diff-*.vhdx")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	opts := testDifferencingOptions(t)
	if size, err := DifferencingSize(opts, 4); err != nil || size != 8*MiB {
		t.Fatalf("maximum bytes: %d, %v", size, err)
	}
	err = WriteDifferencing(t.Context(), file, opts, slices.Values([]uint64{0, 1, 3}), func(index uint64, data []byte) (bool, error) {
		switch index {
		case 0:
			return false, nil
		case 1:
			return true, nil
		case 3:
			if len(data) != 512 {
				t.Fatalf("tail length=%d", len(data))
			}
			copy(data, bytes.Repeat([]byte{7}, len(data)))
			return true, nil
		default:
			t.Fatalf("unexpected block %d", index)
			return false, nil
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	info, err := Inspect(file.Name())
	if err != nil || info.FileSize != 5*MiB {
		t.Fatalf("result=%+v, err=%v", info, err)
	}
	bat, err := metadata.ReadFull(file, int64(info.BATOffset), 32)
	if err != nil {
		t.Fatal(err)
	}
	for index, want := range []uint64{0, PayloadBlockZero, 0, 4*MiB | PayloadBlockFullyPresent} {
		if got := binary.LittleEndian.Uint64(bat[index*8:]); got != want {
			t.Fatalf("BAT[%d]=%#x want %#x", index, got, want)
		}
	}
	payload, err := metadata.ReadFull(file, 4*MiB, MiB)
	if err != nil || !bytes.Equal(payload[:512], bytes.Repeat([]byte{7}, 512)) || !bytes.Equal(payload[512:], make([]byte, MiB-512)) {
		t.Fatalf("incorrect payload or padding: %v", err)
	}
}

func TestWriteDifferencingPropagatesDiskFull(t *testing.T) {
	for _, failure := range []string{"payload", "sync"} {
		t.Run(failure, func(t *testing.T) {
			file, err := os.CreateTemp(t.TempDir(), "diff-*.vhdx")
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			err = WriteDifferencing(t.Context(), fullDifferencingFile{file, failure}, testDifferencingOptions(t), slices.Values([]uint64{0}), func(_ uint64, data []byte) (bool, error) {
				data[0] = 1
				return true, nil
			})
			if !errors.Is(err, syscall.ENOSPC) {
				t.Fatalf("disk full error lost: %v", err)
			}
		})
	}
}

type fullDifferencingFile struct {
	*os.File
	failure string
}

type denseNativeFile struct{ *os.File }

func (file denseNativeFile) WriteAt(data []byte, offset int64) (int, error) {
	info, err := file.Stat()
	if err != nil {
		return 0, err
	}
	if offset > info.Size() {
		return 0, errors.New("write would create an NTFS hole")
	}
	return file.File.WriteAt(data, offset)
}

func (file denseNativeFile) Truncate(size int64) error {
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if size > info.Size() {
		return errors.New("truncate would create an NTFS hole")
	}
	return file.File.Truncate(size)
}

func TestNativeChildLayoutNeverCreatesHoles(t *testing.T) {
	file, err := os.CreateTemp(t.TempDir(), "native-*.vhdx")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	err = WriteDifferencing(t.Context(), denseNativeFile{file}, testDifferencingOptions(t), slices.Values([]uint64{1}), func(_ uint64, data []byte) (bool, error) {
		data[0] = 1
		return true, nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func (file fullDifferencingFile) WriteAt(data []byte, offset int64) (int, error) {
	if file.failure == "payload" && offset >= 4*MiB {
		return 0, syscall.ENOSPC
	}
	return file.File.WriteAt(data, offset)
}

func (file fullDifferencingFile) Sync() error {
	if file.failure == "sync" {
		return syscall.ENOSPC
	}
	return file.File.Sync()
}
