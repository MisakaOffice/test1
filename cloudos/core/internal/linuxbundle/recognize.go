package linuxbundle

import (
	"context"
	"encoding/binary"
	"io"
)

// Recognize is only a routing hint, never validation. A positive result must be
// followed by Preview, and any error from Preview is terminal. For QCOW2 inspect
// only the fixed profile's derived raw location, never an untrusted L1/L2 pointer.
func Recognize(ctx context.Context, in io.ReaderAt, size int64) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if size < int64(len(magic)) {
		return false, nil
	}
	if in == nil {
		return false, invalid("missing source")
	}
	var prefix [8]byte
	if err := readAt(in, prefix[:], 0); err != nil {
		return false, err
	}
	if string(prefix[:]) == magic {
		return true, nil
	}
	if string(prefix[:4]) != "QFI\xfb" || size < 32 {
		return false, nil
	}
	var field [8]byte
	if err := readAt(in, field[:], 24); err != nil {
		return false, err
	}
	g, err := shape(int64(binary.BigEndian.Uint64(field[:])))
	if err != nil {
		return false, nil
	}
	offset := g.metadata() * block
	if offset > size-int64(len(prefix)) {
		return false, nil
	}
	if err := readAt(in, prefix[:], offset); err != nil {
		return false, err
	}
	return string(prefix[:]) == magic, nil
}
