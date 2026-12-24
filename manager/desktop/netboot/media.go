package netboot

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const sector = 2048

type extent struct {
	start, size int64
	dir         bool
}

type Media struct {
	file  *os.File
	size  int64
	files map[string]extent
}

func (media *Media) Close() error { return media.file.Close() }

func (media *Media) File(name string) (*io.SectionReader, bool) {
	entry, ok := media.files[name]
	if !ok {
		return nil, false
	}
	return io.NewSectionReader(media.file, entry.start, entry.size), true
}

var badISO = errors.New("不是支持的 CloudOS Live ISO，或文件已损坏")

func (media *Media) record(data []byte) (extent, error) {
	if len(data) < 34 || int(data[0]) > len(data) || int(data[0]) < 33+int(data[32]) || data[1] != 0 || data[25]&128 != 0 || data[26] != 0 || data[27] != 0 {
		return extent{}, badISO
	}
	block, size := binary.LittleEndian.Uint32(data[2:]), binary.LittleEndian.Uint32(data[10:])
	entry := extent{int64(block) * sector, int64(size), data[25]&2 != 0}
	if block != binary.BigEndian.Uint32(data[6:]) || size != binary.BigEndian.Uint32(data[14:]) || entry.start+entry.size > media.size {
		return extent{}, badISO
	}
	return entry, nil
}

func (media *Media) find(dir extent, name string) (extent, error) {
	if !dir.dir || dir.size < 34 || dir.size > 4<<20 {
		return extent{}, badISO
	}
	data := make([]byte, dir.size)
	if _, err := media.file.ReadAt(data, dir.start); err != nil {
		return extent{}, err
	}
	var found extent
	for pos := 0; pos < len(data); {
		length := int(data[pos])
		if length == 0 {
			pos = (pos/sector + 1) * sector
			continue
		}
		if length < 34 || pos+length > len(data) || pos%sector+length > sector {
			return extent{}, badISO
		}
		record := data[pos : pos+length]
		pos += length
		end := 33 + int(record[32])
		if end > length {
			return extent{}, badISO
		}
		id, _, _ := strings.Cut(string(record[33:end]), ";")
		if !strings.EqualFold(strings.TrimSuffix(id, "."), name) {
			continue
		}
		if found.size != 0 {
			return extent{}, badISO
		}
		entry, err := media.record(record)
		if err != nil || entry.size == 0 {
			return extent{}, badISO
		}
		found = entry
	}
	if found.size == 0 {
		return extent{}, fmt.Errorf("%w：缺少 %s", badISO, name)
	}
	return found, nil
}

func OpenMedia(path string) (*Media, error) {
	if !strings.EqualFold(filepath.Ext(path), ".iso") {
		return nil, badISO
	}
	stat, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !stat.Mode().IsRegular() {
		return nil, badISO
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	media := &Media{file: file, size: stat.Size(), files: make(map[string]extent)}
	if err := media.inspect(); err != nil {
		file.Close()
		return nil, err
	}
	return media, nil
}

func (media *Media) inspect() error {
	var primary [sector]byte
	if _, err := media.file.ReadAt(primary[:], 16*sector); err != nil || string(primary[:7]) != "\x01CD001\x01" || binary.LittleEndian.Uint16(primary[128:]) != sector {
		return badISO
	}
	root, err := media.record(primary[156:])
	if err != nil {
		return err
	}
	config := root
	for _, name := range []string{"boot", "grub", "grub.cfg"} {
		config, err = media.find(config, name)
		if err != nil {
			return err
		}
	}
	if config.dir || config.size > 1<<20 {
		return badISO
	}
	grub := make([]byte, config.size)
	if _, err := media.file.ReadAt(grub, config.start); err != nil || !bytes.Contains(grub, []byte("hostname=cloudos")) || !bytes.Contains(grub, []byte("boot=live")) {
		return badISO
	}
	live, err := media.find(root, "live")
	if err != nil {
		return err
	}
	for _, name := range []string{"vmlinuz", "initrd.img", "filesystem.squashfs"} {
		entry, err := media.find(live, name)
		if err != nil {
			return err
		}
		if entry.dir || entry.size < 1<<20 {
			return badISO
		}
		for _, other := range media.files {
			if entry.start < other.start+other.size && other.start < entry.start+entry.size {
				return badISO
			}
		}
		var head [520]byte
		if _, err := media.file.ReadAt(head[:], entry.start); err != nil {
			return err
		}
		switch name {
		case "vmlinuz":
			if string(head[514:518]) != "HdrS" {
				return badISO
			}
		case "initrd.img":
			if string(head[:6]) != "070701" && string(head[:2]) != "\x1f\x8b" && string(head[:4]) != "\x28\xb5\x2f\xfd" && string(head[:6]) != "\xfd7zXZ\x00" && string(head[:4]) != "\x02\x21\x4c\x18" {
				return badISO
			}
		case "filesystem.squashfs":
			if string(head[:4]) != "hsqs" || binary.LittleEndian.Uint64(head[40:]) > uint64(entry.size) {
				return badISO
			}
		}
		media.files[name] = entry
	}
	return nil
}
