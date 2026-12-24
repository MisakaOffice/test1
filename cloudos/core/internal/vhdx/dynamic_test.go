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

func TestWriteDynamicSkipsAbsentBlocksAndPinsGUIDs(t *testing.T) {
	file, err := os.CreateTemp(t.TempDir(), "dyn-*.vhdx")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	dataWrite, err := NewGUID()
	if err != nil {
		t.Fatal(err)
	}
	diskID, err := NewGUID()
	if err != nil {
		t.Fatal(err)
	}
	opts := CreateOptions{VirtualDiskSize: 3*MiB + 512, BlockSize: MiB, VirtualDiskID: diskID, DataWriteGUID: dataWrite}
	if size, err := DynamicSize(opts, 2); err != nil || size != 6*MiB {
		t.Fatalf("dynamic size: %d, %v", size, err)
	}
	err = WriteDynamic(t.Context(), file, opts, slices.Values([]uint64{0, 1, 3}), func(index uint64, data []byte) (bool, error) {
		switch index {
		case 0:
			return false, nil
		case 1:
			copy(data, bytes.Repeat([]byte{1}, len(data)))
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
	if err != nil {
		t.Fatal(err)
	}
	if info.FileSize != 6*MiB || !info.IsDynamicBase() || info.HasParent || info.LeaveBlocksAllocated || info.Parent != nil ||
		info.DataWriteGUID != dataWrite || info.VirtualDiskID != diskID || info.FileWriteGUID.IsZero() || info.FileWriteGUID == dataWrite {
		t.Fatalf("unexpected dynamic base: %+v", info)
	}
	bat, err := metadata.ReadFull(file, int64(info.BATOffset), 32)
	if err != nil {
		t.Fatal(err)
	}
	for index, want := range []uint64{0, 4*MiB | PayloadBlockFullyPresent, 0, 5*MiB | PayloadBlockFullyPresent} {
		if got := binary.LittleEndian.Uint64(bat[index*8:]); got != want {
			t.Fatalf("BAT[%d]=%#x want %#x", index, got, want)
		}
	}
	payload, err := metadata.ReadFull(file, 5*MiB, MiB)
	if err != nil || !bytes.Equal(payload[:512], bytes.Repeat([]byte{7}, 512)) || !bytes.Equal(payload[512:], make([]byte, MiB-512)) {
		t.Fatalf("incorrect payload or padding: %v", err)
	}
}

func TestWriteDynamicRejectsParentAndPropagatesDiskFull(t *testing.T) {
	file, err := os.CreateTemp(t.TempDir(), "dyn-*.vhdx")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := WriteDynamic(t.Context(), file, testDifferencingOptions(t), slices.Values([]uint64{0}), func(uint64, []byte) (bool, error) { return true, nil }); err == nil {
		t.Fatal("accepted a parent for a dynamic VHDX")
	}
	opts := CreateOptions{VirtualDiskSize: 2 * MiB, BlockSize: MiB}
	err = WriteDynamic(t.Context(), fullDifferencingFile{file, "payload"}, opts, slices.Values([]uint64{0}), func(_ uint64, data []byte) (bool, error) {
		data[0] = 1
		return true, nil
	})
	if !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("disk full error lost: %v", err)
	}
}
