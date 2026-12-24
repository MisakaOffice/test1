package userdisk

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"testing"

	"clouddesktop/cloudos/core/internal/vhdx"
)

func TestInvalidOwnerRejected(t *testing.T) {
	for _, owner := range []Owner{
		{ID: "../alice", WindowsSID: "S-1-5-21-100-200-300-1001"},
		{ID: "ALICE", WindowsSID: "S-1-5-21-100-200-300-1001"},
		{ID: "con", WindowsSID: "S-1-5-21-100-200-300-1001"},
		{ID: "alice", WindowsSID: "S-1-5-18"},
		{ID: "alice", WindowsSID: "S-1-5-21-100-200-300-4294967296"},
	} {
		manager := Manager{}
		status, err := manager.Status(t.Context(), owner)
		if status.State != StateUnavailable || !errors.Is(err, ErrInvalidOwner) {
			t.Errorf("Status(%+v) = %+v, %v", owner, status, err)
		}
	}
}

func TestGPTRequiresOneBasicDataPartitionAndBothCopies(t *testing.T) {
	diskID, _ := vhdx.NewGUID()
	partitionID, _ := vhdx.NewGUID()
	const capacity = MinCapacityBytes
	image := make([]byte, capacity)
	if err := writeGPT(bytesWriterAt(image), capacity, diskID, partitionID); err != nil {
		t.Fatal(err)
	}
	if err := verifyGPT(bytes.NewReader(image), capacity, diskID, partitionID); err != nil {
		t.Fatal(err)
	}
	for _, offset := range []int{450, sectorBytes + 16, 2 * sectorBytes, capacity - sectorBytes + 16, capacity - 2*sectorBytes} {
		image[offset] ^= 1
		if err := verifyGPT(bytes.NewReader(image), capacity, diskID, partitionID); err == nil {
			t.Errorf("accepted modified GPT byte %d", offset)
		}
		image[offset] ^= 1
	}
	if err := verifyGPT(bytes.NewReader(image), capacity, partitionID, diskID); err == nil {
		t.Fatal("accepted unexpected GPT identity")
	}
}

type bytesWriterAt []byte

func (data bytesWriterAt) WriteAt(source []byte, offset int64) (int, error) {
	if offset < 0 || offset+int64(len(source)) > int64(len(data)) {
		return 0, io.ErrShortWrite
	}
	return copy(data[offset:], source), nil
}

func testNTFSBoot(sectors int64) []byte {
	boot := make([]byte, sectorBytes)
	copy(boot, "\xeb\x52\x90NTFS    ")
	binary.LittleEndian.PutUint16(boot[11:], sectorBytes)
	boot[13] = 8
	binary.LittleEndian.PutUint32(boot[28:], partitionStartLBA)
	binary.LittleEndian.PutUint64(boot[40:], uint64(sectors-1))
	binary.LittleEndian.PutUint64(boot[48:], 4)
	binary.LittleEndian.PutUint64(boot[56:], 8)
	boot[64] = 0xf6
	boot[68] = 1
	binary.LittleEndian.PutUint64(boot[72:], 12345678)
	binary.LittleEndian.PutUint16(boot[510:], 0xaa55)
	return boot
}

func TestBudgetDoesNotSpendReserveOrExistingGrowth(t *testing.T) {
	const reserve = 80 * mib
	const existing = 70 * mib
	const capacity = 64 * mib
	const headroom = 150 * mib
	if err := checkBudget(reserve+existing+headroom, reserve, existing, headroom, capacity); err != nil {
		t.Fatalf("exact fit rejected: %v", err)
	}
	for _, free := range []int64{0, reserve - 1, reserve + existing - 1, reserve + existing + headroom - 1} {
		err := checkBudget(free, reserve, existing, headroom, capacity)
		var quota *QuotaError
		if !errors.Is(err, ErrQuota) || !errors.As(err, &quota) || quota.RequestedBytes != capacity || quota.AvailableBytes >= headroom {
			t.Errorf("budget with %d free: %v", free, err)
		}
	}
}
