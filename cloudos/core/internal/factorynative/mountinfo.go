package factorynative

import (
	"bufio"
	"errors"
	"io"
	"strconv"
	"strings"
)

type mountEntry struct {
	dev, root, target, options, kind, source, superOptions string
}

func parseMountInfo(reader io.Reader) ([]mountEntry, error) {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), 1<<20)
	var mounts []mountEntry
	for scanner.Scan() {
		front, back, ok := strings.Cut(scanner.Text(), " - ")
		fields, fs := strings.Fields(front), strings.Fields(back)
		if !ok || len(fields) < 6 || len(fs) != 3 {
			return nil, errors.New("malformed Linux mountinfo")
		}
		root, errRoot := mountText(fields[3])
		target, errTarget := mountText(fields[4])
		source, errSource := mountText(fs[1])
		if err := errors.Join(errRoot, errTarget, errSource); err != nil {
			return nil, err
		}
		mounts = append(mounts, mountEntry{fields[2], root, target, fields[5], fs[0], source, fs[2]})
		if len(mounts) > 32768 {
			return nil, errors.New("too many Linux mounts to verify")
		}
	}
	if len(mounts) == 0 && scanner.Err() == nil {
		return nil, errors.New("missing Linux mountinfo entries")
	}
	return mounts, scanner.Err()
}

func mountText(input string) (string, error) {
	var result strings.Builder
	for index := 0; index < len(input); index++ {
		if input[index] != '\\' {
			result.WriteByte(input[index])
			continue
		}
		if index+4 > len(input) {
			return "", errors.New("short mountinfo escape")
		}
		value, err := strconv.ParseUint(input[index+1:index+4], 8, 8)
		if err != nil || (value != ' ' && value != '\t' && value != '\n' && value != '\\') {
			return "", errors.New("invalid mountinfo escape")
		}
		result.WriteByte(byte(value))
		index += 3
	}
	return result.String(), nil
}

func (entry mountEntry) hasOptions(options ...string) bool {
	for _, option := range options {
		if !strings.Contains(","+entry.options+",", ","+option+",") {
			return false
		}
	}
	return true
}

func liveDirectory(path string) bool {
	return strings.HasPrefix(path, "/run/live/") || strings.HasPrefix(path, "/usr/lib/live/mount/") || strings.HasPrefix(path, "/lib/live/mount/")
}

func validLiveLoop(mounts []mountEntry, dev, backing string) bool {
	if !strings.HasSuffix(backing, ".squashfs") || !strings.Contains(backing, "/live/") || !strings.HasPrefix(backing, "/") {
		return false
	}
	for _, entry := range mounts {
		if entry.dev == dev && entry.root == "/" && entry.kind == "squashfs" && entry.hasOptions("ro") && liveDirectory(entry.target) {
			return true
		}
	}
	return false
}
