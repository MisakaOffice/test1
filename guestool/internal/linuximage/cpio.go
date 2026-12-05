package linuximage

import (
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
)

type archive struct {
	output        io.Writer
	seen          map[string]bool
	offset, inode uint32
}

func newArchive(output io.Writer) *archive {
	return &archive{output: output, seen: make(map[string]bool)}
}

func (archive *archive) add(name string, mode uint32, data []byte) error {
	if name == "" || name == "." || name == ".." || name == "TRAILER!!!" || path.Clean(name) != name ||
		strings.HasPrefix(name, "/") || strings.HasPrefix(name, "../") || strings.ContainsAny(name, "\\\x00") || archive.seen[name] {
		return fmt.Errorf("unsafe or duplicate initramfs entry %q", name)
	}
	archive.seen[name] = true
	return archive.entry(name, mode, data, 0, 0)
}

func (archive *archive) entry(name string, mode uint32, data []byte, major, minor uint32) error {
	archive.inode++
	fields := []uint32{archive.inode, mode, 0, 0, 1, 0, uint32(len(data)), 0, 0, major, minor, uint32(len(name) + 1), 0}
	header := []byte("070701")
	for _, field := range fields {
		header = fmt.Appendf(header, "%08x", field)
	}
	if err := archive.write(header); err != nil {
		return err
	}
	if err := archive.write(append([]byte(name), 0)); err != nil {
		return err
	}
	var padding [3]byte
	if err := archive.write(padding[:(-archive.offset)&3]); err != nil {
		return err
	}
	if err := archive.write(data); err != nil {
		return err
	}
	return archive.write(padding[:(-archive.offset)&3])
}

func (archive *archive) write(data []byte) error {
	if len(data) == 0 {
		return nil
	}
	count, err := archive.output.Write(data)
	archive.offset += uint32(count)
	if count != len(data) {
		return errors.Join(io.ErrShortWrite, err)
	}
	return err
}

func (archive *archive) close() error { return archive.entry("TRAILER!!!", 0, nil, 0, 0) }
