package factorynative

import (
	"errors"
	"fmt"
)

func checkMicrosoftEFI(data []byte) error {
	if len(data) < 512 || string(data[:2]) != "MZ" {
		return errors.New("ESP does not provide an expected Microsoft EFI executable")
	}
	pe := uint64(le.Uint32(data[60:]))
	if pe < 64 || pe+24 > uint64(len(data)) {
		return errors.New("ESP Microsoft EFI PE header is truncated")
	}
	header := data[pe:]
	optional := int(le.Uint16(header[20:]))
	if string(header[:4]) != "PE\x00\x00" || le.Uint16(header[4:]) != 0x8664 || optional < 120 || len(header) < 24+optional ||
		le.Uint16(header[24:]) != 0x20b || le.Uint16(header[24+68:]) != 10 {
		return fmt.Errorf("%s is not an x64 EFI application", windowsEFI)
	}
	return nil
}
