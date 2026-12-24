package linuxbundle

import (
	"bufio"
	"bytes"
	"compress/flate"
	"context"
	"encoding/binary"
	"fmt"
	"io"
)

// This deliberately narrower imagebundle-style v3 profile fixes every mapping. Untrusted
// offsets are never followed. Compression lives inside the raw stream, not in QCOW2 L2 entries.
type geometry struct{ data, l2, refs int64 }

func ceil(n, d int64) int64 { return (n + d - 1) / d }
func shape(size int64) (geometry, error) {
	if size < block || size > maxRaw || size%block != 0 {
		return geometry{}, invalid("QCOW2 virtual size")
	}
	data := size / block
	l2 := ceil(data, block/8)
	refs := int64(1)
	for {
		next := ceil(3+l2+refs+data, block/2)
		if next == refs {
			break
		}
		refs = next
	}
	if l2 > block/8 || refs > block/8 {
		return geometry{}, invalid("QCOW2 table dimensions")
	}
	return geometry{data, l2, refs}, nil
}
func (g geometry) metadata() int64 { return 3 + g.refs + g.l2 }

func QCOW2SizeBound(members []Member) (int64, error) {
	if len(members) != 3 && len(members) != 6 {
		return 0, invalid("incomplete slot inventory")
	}
	size := int64(headerSize)
	for index, member := range members {
		if err := inventory(index, member.Slot, member.Kind, member.Size); err != nil {
			return 0, err
		}
		size += member.Size
	}
	geometry, err := shape(align(size))
	if err != nil {
		return 0, err
	}
	return (geometry.metadata() + geometry.data) * block, nil
}

func (g geometry) table(index int64, buf []byte) {
	clear(buf)
	be := binary.BigEndian
	const copied = uint64(1) << 63
	switch {
	case index == 0:
		copy(buf, "QFI\xfb")
		be.PutUint32(buf[4:], 3)
		be.PutUint32(buf[20:], 16)
		be.PutUint64(buf[24:], uint64(g.data*block))
		be.PutUint32(buf[36:], uint32(g.l2))
		be.PutUint64(buf[40:], block)
		be.PutUint64(buf[48:], 2*block)
		be.PutUint32(buf[56:], 1)
		be.PutUint32(buf[96:], 4)
		be.PutUint32(buf[100:], 104)
	case index == 1:
		for entry := range g.l2 {
			be.PutUint64(buf[8*entry:], copied|uint64((3+g.refs+entry)*block))
		}
	case index == 2:
		for entry := range g.refs {
			be.PutUint64(buf[8*entry:], uint64((3+entry)*block))
		}
	case index < 3+g.refs:
		count := min(int64(block/2), g.metadata()+g.data-(index-3)*(block/2))
		for entry := range count {
			be.PutUint16(buf[2*entry:], 1)
		}
	default:
		first := (index - 3 - g.refs) * (block / 8)
		count := min(int64(block/8), g.data-first)
		for entry := range count {
			be.PutUint64(buf[8*entry:], copied|uint64((g.metadata()+first+entry)*block))
		}
	}
}
func writeShell(ctx context.Context, out io.Writer, size int64) error {
	g, err := shape(size)
	if err != nil {
		return err
	}
	buf := make([]byte, block)
	for index := range g.metadata() {
		if err := ctx.Err(); err != nil {
			return err
		}
		g.table(index, buf)
		if err := write(out, buf); err != nil {
			return err
		}
	}
	return nil
}
func openShell(ctx context.Context, in io.ReaderAt, size int64) (io.ReaderAt, int64, error) {
	var header [32]byte
	if err := readAt(in, header[:], 0); err != nil {
		return nil, 0, err
	}
	virtual := int64(binary.BigEndian.Uint64(header[24:]))
	g, err := shape(virtual)
	if err != nil {
		return nil, 0, err
	}
	offset := g.metadata() * block
	if size != offset+virtual {
		return nil, 0, invalid("QCOW2 physical length")
	}
	actual, expected := make([]byte, block), make([]byte, block)
	for index := range g.metadata() {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		if err := readAt(in, actual, index*block); err != nil {
			return nil, 0, err
		}
		g.table(index, expected)
		if !bytes.Equal(actual, expected) {
			return nil, 0, invalid("noncanonical QCOW2 metadata")
		}
	}
	return io.NewSectionReader(in, offset, virtual), virtual, nil
}

type checkedReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r checkedReader) Read(data []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(data)
}

func inflate(ctx context.Context, dst io.Writer, section *io.SectionReader, member Member) error {
	buffer := bufio.NewReader(checkedReader{ctx, section})
	decoder := flate.NewReader(buffer)
	defer decoder.Close()
	if err := copyN(ctx, dst, decoder, member.Size); err != nil {
		return err
	}
	var extra [1]byte
	if n, err := decoder.Read(extra[:]); n != 0 || err != io.EOF {
		return invalid("excess output or incomplete DEFLATE stream")
	}
	if _, err := buffer.ReadByte(); err != io.EOF {
		return fmt.Errorf("%w: trailing compressed input or read failure", ErrFormat)
	}
	return nil
}
