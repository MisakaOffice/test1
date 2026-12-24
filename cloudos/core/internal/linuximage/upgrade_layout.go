package linuximage

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"debug/buildinfo"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strconv"
	"strings"
)

const maxInitrdBytes = 1 << 30

var errDesktopArchive = errors.New("unrecognized or damaged CloudOS initrd archive")

func ReadWinCacheHelpers(rootHelperPath, shutdownHelperPath string) ([]byte, []byte, error) {
	read := func(name, command string) ([]byte, error) {
		info, err := os.Lstat(name)
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() || runtime.GOOS != "windows" && info.Mode().Perm()&0022 != 0 {
			return nil, fmt.Errorf("unsafe CloudOS helper: %s", name)
		}
		data, err := regularBytes(name, 32<<20)
		if err != nil {
			return nil, err
		}
		build, err := buildinfo.Read(bytes.NewReader(data))
		if err != nil || build.Path != "clouddesktop/cloudos/core/cmd/"+command {
			return nil, fmt.Errorf("expected %s executable: %s", command, name)
		}
		settings := make(map[string]string)
		for _, setting := range build.Settings {
			settings[setting.Key] = setting.Value
		}
		if settings["GOOS"] != "linux" || settings["GOARCH"] != "amd64" || settings["CGO_ENABLED"] != "0" {
			return nil, fmt.Errorf("expected CGO_ENABLED=0 Linux/amd64 helper: %s", name)
		}
		return data, nil
	}
	helper, err := read(rootHelperPath, "cloudos-linux-root")
	if err != nil {
		return nil, nil, err
	}
	shutdown, err := read(shutdownHelperPath, "cloudos-linux-shutdown")
	if err != nil {
		return nil, nil, err
	}
	return helper, shutdown, nil
}

func RefreshWinCacheInitrd(output io.Writer, source io.ReaderAt, size int64, helper, shutdown []byte) error {
	base, extras, err := desktopBase(source, size)
	if err != nil {
		return err
	}
	if base == size {
		return errDesktopArchive
	}
	suffix, err := desktopSuffix(helper, shutdown, extras)
	if err != nil {
		return err
	}
	return writeInitrdParts(output, source, base, suffix)
}

func writeInitrdParts(output io.Writer, source io.ReaderAt, base int64, suffix []byte) error {
	padding := (-base) & 3
	if base <= 0 || base+padding+int64(len(suffix)) > maxInitrdBytes {
		return errors.New("empty or oversized distribution initramfs")
	}
	if _, err := io.CopyN(output, io.NewSectionReader(source, 0, base), base); err != nil {
		return err
	}
	if _, err := bytes.NewReader(make([]byte, padding)).WriteTo(output); err != nil {
		return err
	}
	_, err := bytes.NewReader(suffix).WriteTo(output)
	return err
}

func desktopBase(source io.ReaderAt, size int64) (int64, []ExtraInitrdFile, error) {
	if size <= 0 || size > maxInitrdBytes {
		return 0, nil, errDesktopArchive
	}
	var extras []ExtraInitrdFile
	var block [64 << 10]byte
	end := size
	attempts := 0
	for depth := 0; depth < 16; depth++ {
		found := false
		floor := max(int64(0), end-(81<<20)) &^ 3
		for limit := end; limit > floor && !found; {
			start := max(floor, (limit-int64(len(block))+3)&^3)
			chunk := block[:limit-start]
			if _, err := source.ReadAt(chunk, start); err != nil {
				return 0, nil, err
			}
			for offset := (len(chunk) - 3) &^ 3; offset >= 0; offset -= 4 {
				if chunk[offset] != 0x1f || chunk[offset+1] != 0x8b || chunk[offset+2] != 8 {
					continue
				}
				attempts++
				if attempts > 128 {
					return 0, nil, errDesktopArchive
				}
				candidate := start + int64(offset)
				module, recognized, err := readDesktopArchive(io.NewSectionReader(source, candidate, end-candidate), depth > 0)
				if err != nil {
					return 0, nil, fmt.Errorf("CloudOS initrd at %d: %w", candidate, err)
				}
				if !recognized {
					continue
				}
				if depth == 0 && module != nil {
					extras = []ExtraInitrdFile{*module}
				}
				end, found = candidate, true
				break
			}
			limit = start
		}
		if !found {
			return end, extras, nil
		}
	}
	return 0, nil, errDesktopArchive
}

func readDesktopArchive(source io.Reader, padded bool) (*ExtraInitrdFile, bool, error) {
	input := bufio.NewReader(source)
	stream, err := gzip.NewReader(input)
	if err != nil {
		return nil, false, nil
	}
	defer stream.Close()
	stream.Multistream(false)
	archive := bufio.NewReaderSize(stream, 512)
	prefix, err := archive.Peek(110 + len("cloudos-root\x00"))
	if err != nil || !bytes.HasPrefix(prefix, []byte("070701")) || string(prefix[110:]) != "cloudos-root\x00" {
		return nil, false, nil
	}
	var module *ExtraInitrdFile
	var previous string
	for index := 0; index < 5; index++ {
		var header [110]byte
		if _, err := io.ReadFull(archive, header[:]); err != nil || string(header[:6]) != "070701" {
			return nil, true, errDesktopArchive
		}
		length, err := strconv.ParseUint(string(header[94:102]), 16, 32)
		if err != nil || length < 2 || length > 64 {
			return nil, true, errDesktopArchive
		}
		name := make([]byte, (110+length+3)&^3-110)
		if _, err := io.ReadFull(archive, name); err != nil || name[length-1] != 0 {
			return nil, true, errDesktopArchive
		}
		key := string(name[:length-1])
		size, err := strconv.ParseUint(string(header[54:62]), 16, 32)
		if err != nil || size > 32<<20 || size == 0 && key != "TRAILER!!!" {
			return nil, true, errDesktopArchive
		}
		switch {
		case index == 0 && key == "cloudos-root", previous == "cloudos-root" && key == "cloudos-linux-shutdown":
			if _, err := io.CopyN(io.Discard, archive, int64(size)); err != nil {
				return nil, true, err
			}
		case previous == "cloudos-linux-shutdown" && isNTFSModule(key) && size <= 16<<20:
			module = &ExtraInitrdFile{Name: key, Mode: 0100644, Data: make([]byte, size)}
			if _, err := io.ReadFull(archive, module.Data); err != nil {
				return nil, true, err
			}
		case (previous == "cloudos-root" || previous == "cloudos-linux-shutdown" || isNTFSModule(previous)) && key == "scripts/cloudos" && size <= 64<<10:
			hook := make([]byte, size)
			if _, err := io.ReadFull(archive, hook); err != nil || !bytes.Contains(hook, []byte("/cloudos-root")) {
				return nil, true, errDesktopArchive
			}
		case previous == "scripts/cloudos" && key == "TRAILER!!!" && size == 0:
			if _, err := archive.ReadByte(); err != io.EOF {
				return nil, true, errDesktopArchive
			}
			tail, err := io.ReadAll(io.LimitReader(input, 4))
			if err != nil || len(tail) > 3 || !padded && len(tail) != 0 || len(bytes.Trim(tail, "\x00")) != 0 {
				return nil, true, errDesktopArchive
			}
			return module, true, nil
		default:
			return nil, true, errDesktopArchive
		}
		if _, err := archive.Discard(int((-size) & 3)); err != nil {
			return nil, true, err
		}
		previous = key
	}
	return nil, true, errDesktopArchive
}

func isNTFSModule(name string) bool {
	suffix, ok := strings.CutPrefix(name, "cloudos-ntfs3.ko")
	return ok && (suffix == "" || suffix == ".gz" || suffix == ".xz" || suffix == ".zst")
}
