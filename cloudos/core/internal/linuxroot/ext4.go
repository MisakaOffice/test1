package linuxroot

import (
	"encoding/binary"
	"errors"
	"io"
)

func CheckCleanExt4(input io.ReaderAt) error {
	var block [1024]byte
	if _, err := input.ReadAt(block[:], 1024); err != nil {
		return err
	}
	features := binary.LittleEndian.Uint32(block[96:100])
	if binary.LittleEndian.Uint16(block[56:58]) != 0xef53 || binary.LittleEndian.Uint16(block[58:60]) != 1 || features&0x40 == 0 || features&4 != 0 {
		return errors.New("not a clean ext4 extent filesystem; offline filesystem check required")
	}
	return nil
}
