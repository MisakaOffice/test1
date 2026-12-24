package linuxlan

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"clouddesktop/cloudos/core/internal/imagebundle"
	"clouddesktop/cloudos/core/internal/linuxbundle"
	"clouddesktop/cloudos/core/internal/linuxstore"
)

const (
	bundleHeader    = 16 << 10
	bundleAlignment = 64 << 10
)

type extentView struct {
	parts []*io.SectionReader
	size  int64
}

func (view *extentView) add(reader io.ReaderAt, size int64) {
	view.parts = append(view.parts, io.NewSectionReader(reader, 0, size))
	view.size += size
}

func (view *extentView) pad(alignment int64) []byte {
	padding := make([]byte, -view.size&(alignment-1))
	view.add(bytes.NewReader(padding), int64(len(padding)))
	return padding
}

func (view *extentView) ReadAt(output []byte, offset int64) (int, error) {
	if offset < 0 || offset > view.size {
		return 0, io.EOF
	}
	total := 0
	for _, part := range view.parts {
		if total == len(output) {
			break
		}
		if offset >= part.Size() {
			offset -= part.Size()
			continue
		}
		want := int(min(int64(len(output)-total), part.Size()-offset))
		count, err := part.ReadAt(output[total:total+want], offset)
		total += count
		if count != want || err != nil && err != io.EOF {
			if err == nil || err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			return total, err
		}
		offset = 0
	}
	if total != len(output) {
		return total, io.EOF
	}
	return total, nil
}

func encodeHeader(magic string, size int, value any) ([]byte, error) {
	data, err := json.Marshal(value)
	if err != nil || len(data) > size-12 {
		return nil, errors.New("invalid Linux stream header")
	}
	header := make([]byte, size)
	copy(header, magic)
	binary.BigEndian.PutUint32(header[8:], uint32(len(data)))
	copy(header[12:], data)
	return header, nil
}

type slotView struct {
	header  slotStreamHeader
	readers []io.ReaderAt
	source  imagebundle.Source
}

func (slot *slotView) seal(ctx context.Context, header []byte) error {
	view := &extentView{}
	view.add(bytes.NewReader(header), int64(len(header)))
	digest := sha256.New()
	digest.Write(header)
	buffer := make([]byte, 256<<10)
	for index, member := range slot.header.Members {
		reader := slot.readers[index]
		view.add(reader, member.Size)
		hash := sha256.New()
		for offset := int64(0); offset < member.Size; {
			if err := ctx.Err(); err != nil {
				return err
			}
			chunk := buffer[:min(int64(len(buffer)), member.Size-offset)]
			if _, err := reader.ReadAt(chunk, offset); err != nil {
				return err
			}
			digest.Write(chunk)
			hash.Write(chunk)
			offset += int64(len(chunk))
		}
		if hex.EncodeToString(hash.Sum(nil)) != member.SHA256 {
			return fmt.Errorf("Linux LAN %s/%s checksum mismatch", member.Slot, member.Kind)
		}
	}
	digest.Write(view.pad(512))
	slot.source = imagebundle.Source{Reader: view, Size: view.size, SHA256: hex.EncodeToString(digest.Sum(nil))}
	return ctx.Err()
}

type openFiles []*os.File

func (files *openFiles) open(root *os.Root, name string, size int64) (*os.File, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() != size {
		return nil, fmt.Errorf("invalid Linux LAN file %s", name)
	}
	file, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	*files = append(*files, file)
	pinned, err := file.Stat()
	if err != nil || !os.SameFile(pinned, info) || pinned.Size() != size {
		return nil, fmt.Errorf("Linux LAN file changed: %s", name)
	}
	return file, nil
}

func (files *openFiles) close() {
	for _, file := range *files {
		file.Close()
	}
	*files = nil
}

func (files *openFiles) published(ctx context.Context, root, cache *os.Root, row linuxstore.Row, name string) (slotView, error) {
	header := slotStreamHeader{Slot: name, SystemID: row.SystemID, LineageID: row.LineageID, Revision: 1}
	if name == "V1" {
		header.Revision = row.Revision
	}
	var slot slotView
	for _, member := range row.Members {
		if member.Slot != name {
			continue
		}
		var file *os.File
		var err error
		if member.Kind == "root.ext4" && row.CachePARTUUID != "" {
			file, err = linuxstore.OpenCacheImage(cache, row.InstanceID, strings.ToLower(name))
			if err == nil {
				*files = append(*files, file)
				if info, statErr := file.Stat(); statErr != nil || info.Size() != member.Size {
					return slotView{}, errors.New("invalid Linux LAN cache image size")
				}
			}
		} else {
			file, err = files.open(root, filepath.Join(row.InstanceID, strings.ToLower(name), member.Kind), member.Size)
		}
		if err != nil {
			return slotView{}, err
		}
		member.Stored, member.Codec = member.Size, "none"
		header.Members = append(header.Members, member)
		slot.readers = append(slot.readers, file)
	}
	slot.header = header
	encoded, err := encodeHeader(slotStreamMagic, slotHeaderSize, header)
	if err != nil {
		return slotView{}, err
	}
	err = slot.seal(ctx, encoded)
	return slot, err
}

func (files *openFiles) staged(ctx context.Context, root *os.Root, name string, expected imagebundle.Member) (slotView, error) {
	file, err := files.open(root, name, expected.Size)
	if err != nil {
		return slotView{}, err
	}
	var slot slotView
	header := make([]byte, slotHeaderSize)
	if _, err := file.ReadAt(header, 0); err != nil {
		return slotView{}, err
	}
	length := binary.BigEndian.Uint32(header[8:])
	if string(header[:8]) != slotStreamMagic || length == 0 || length > slotHeaderSize-12 {
		return slotView{}, errors.New("corrupt Linux LAN slot header")
	}
	if err := json.Unmarshal(header[12:12+length], &slot.header); err != nil || slot.header.Slot != string(expected.Slot) || len(slot.header.Members) != 3 {
		return slotView{}, errors.New("unexpected Linux LAN slot inventory")
	}
	canonical, err := encodeHeader(slotStreamMagic, slotHeaderSize, slot.header)
	if err != nil || !bytes.Equal(header, canonical) {
		return slotView{}, errors.New("noncanonical Linux LAN slot header")
	}
	offset := int64(slotHeaderSize)
	for index, member := range slot.header.Members {
		kind := [...]string{"kernel", "initrd", "root.ext4"}[index]
		if member.Slot != slot.header.Slot || member.Kind != kind || member.Size <= 0 || member.Size > expected.Size-offset || member.Codec != "none" || member.Stored != member.Size {
			return slotView{}, errors.New("invalid Linux LAN member bounds")
		}
		slot.readers = append(slot.readers, io.NewSectionReader(file, offset, member.Size))
		offset += member.Size
	}
	if expected.Size%512 != 0 || expected.Size-offset >= 512 {
		return slotView{}, errors.New("invalid Linux LAN stream size")
	}
	var padding [512]byte
	if _, err := file.ReadAt(padding[:expected.Size-offset], offset); err != nil || padding != [512]byte{} {
		return slotView{}, errors.New("invalid Linux LAN padding")
	}
	if err := slot.seal(ctx, header); err != nil {
		return slotView{}, err
	}
	if slot.source.SHA256 != expected.SHA256 {
		return slotView{}, imagebundle.ErrIntegrity
	}
	return slot, nil
}

func rawBundle(release linuxbundle.Release, slots ...slotView) (*extentView, [32]byte, error) {
	manifest := linuxbundle.Manifest{Version: 1, Release: release}
	for _, slot := range slots {
		manifest.Members = append(manifest.Members, slot.header.Members...)
	}
	digest, err := linuxbundle.ManifestDigest(manifest)
	if err != nil {
		return nil, digest, err
	}
	header, err := encodeHeader("CLDLNX01", bundleHeader, manifest)
	if err != nil {
		return nil, digest, err
	}
	view := &extentView{}
	view.add(bytes.NewReader(header), bundleHeader)
	for _, slot := range slots {
		for index, member := range slot.header.Members {
			view.add(slot.readers[index], member.Size)
		}
	}
	view.pad(bundleAlignment)
	return view, digest, nil
}
