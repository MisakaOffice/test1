package distchunk

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"os"
)

const (
	journalName       = "chunks.state"
	journalMagic      = "CDCHUNK1"
	journalHeaderSize = int64(len(journalMagic) + len(Hash{}) + 1 + 8)
)

var (
	ErrResumeMismatch = errors.New("chunk journal belongs to a different or unrecognized task")
	ErrReceiverBusy   = errors.New("chunk receiver directory is already open")
	ErrIncomplete     = errors.New("chunk receiver is incomplete")
)

func bitmapSize(placements int) int {
	return placements/8 + min(placements%8, 1)
}

func journalHeader(root Hash, plan ReceivePlan) []byte {
	header := append([]byte(journalMagic), root[:]...)
	header = append(header, plan.sealedMask)
	return binary.BigEndian.AppendUint64(header, uint64(plan.placements))
}

func openRegular(root *os.Root, name string, flags int) (*os.File, error) {
	before, err := root.Lstat(name)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if before != nil && !before.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular staging file: %s", name)
	}
	if before == nil && flags&os.O_CREATE != 0 {
		flags |= os.O_EXCL
	}
	file, err := root.OpenFile(name, flags, 0600)
	if err != nil {
		return nil, err
	}
	actual, statErr := file.Stat()
	after, pathErr := root.Lstat(name)
	if statErr != nil || pathErr != nil || !actual.Mode().IsRegular() || !os.SameFile(after, actual) ||
		(before != nil && !os.SameFile(before, actual)) {
		return nil, errors.Join(fmt.Errorf("staging file changed: %s", name), statErr, pathErr, file.Close())
	}
	if err := requireSingleLink(file, actual); err != nil {
		return nil, errors.Join(fmt.Errorf("invalid staging file %s: %w", name, err), file.Close())
	}
	return file, nil
}

func prepareJournal(file *os.File, root Hash, plan ReceivePlan, fresh bool) ([]byte, bool, error) {
	info, err := file.Stat()
	if err != nil {
		return nil, false, err
	}
	header := journalHeader(root, plan)
	bits := make([]byte, bitmapSize(plan.placements))
	if fresh {
		if _, err := file.WriteAt(header, 0); err != nil {
			return nil, false, err
		}
		if err := file.Truncate(plan.JournalBytes); err != nil {
			return nil, false, err
		}
		return bits, false, file.Sync()
	}
	saved := make([]byte, len(header))
	if _, err := file.ReadAt(saved, 0); err != nil || !bytes.Equal(saved, header) {
		return nil, false, errors.Join(ErrResumeMismatch, err)
	}
	if info.Size() != plan.JournalBytes {
		return bits, true, nil
	}
	if len(bits) != 0 {
		if _, err := file.ReadAt(bits, int64(len(header))); err != nil {
			return nil, false, err
		}
	}
	return bits, false, nil
}

func bitSet(bits []byte, index int) bool {
	return bits[index/8]&(1<<(index%8)) != 0
}

func markBit(bits []byte, index int, value bool) {
	mask := byte(1 << (index % 8))
	if value {
		bits[index/8] |= mask
	} else {
		bits[index/8] &^= mask
	}
}
