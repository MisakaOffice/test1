package oscapture

import (
	"bytes"
	"debug/pe"
	"errors"
	"fmt"
	"io"
	"math/bits"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

var (
	deviceNumber = regexp.MustCompile(`^[0-9]+:[0-9]+$`)
	devicePath   = regexp.MustCompile(`^/dev/[A-Za-z0-9][A-Za-z0-9_.-]*$`)
	releaseID    = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)
)

func liveMedium(cmdline, mounts string) (string, error) {
	if !slices.Contains(strings.Fields(cmdline), "boot=live") {
		return "", errUnsupportedHost
	}
	root, medium := "", ""
	for line := range strings.SplitSeq(mounts, "\n") {
		left, right, ok := strings.Cut(line, " - ")
		fields, filesystem := strings.Fields(left), strings.Fields(right)
		if !ok || len(fields) < 6 || len(filesystem) < 3 {
			continue
		}
		switch fields[4] {
		case "/":
			if root != "" {
				return "", errUnsupportedHost
			}
			root = filesystem[0]
		case "/run/live/medium", "/lib/live/mount/medium":
			if medium != "" || fields[3] != "/" || !deviceNumber.MatchString(fields[2]) || strings.HasPrefix(fields[2], "0:") ||
				!slices.Contains(strings.Split(fields[5], ","), "ro") || !slices.Contains(strings.Split(filesystem[2], ","), "ro") {
				return "", errors.New("cannot prove the Live medium is a read-only physical device")
			}
			medium = fields[2]
		}
	}
	if root != "overlay" || medium == "" {
		return "", errUnsupportedHost
	}
	return medium, nil
}

func linuxRelease(data []byte) (string, bool) {
	fields := make(map[string]string)
	for line := range strings.SplitSeq(string(data), "\n") {
		key, value, ok := strings.Cut(line, "=")
		if !ok || !slices.Contains([]string{"ID", "NAME", "PRETTY_NAME", "VERSION_ID"}, key) {
			continue
		}
		if _, exists := fields[key]; exists {
			return "", false
		}
		value = strings.Trim(strings.TrimSpace(value), `"'`)
		if len(value) > 160 || strings.ContainsFunc(value, unicode.IsControl) {
			return "", false
		}
		fields[key] = value
	}
	if !releaseID.MatchString(fields["ID"]) {
		return "", false
	}
	if name := fields["PRETTY_NAME"]; name != "" {
		return name, true
	}
	if name := fields["NAME"]; name != "" {
		return strings.TrimSpace(name + " " + fields["VERSION_ID"]), true
	}
	return "", false
}

func windowsVersion(data []byte) (string, error) {
	file, err := pe.NewFile(bytes.NewReader(data))
	if err != nil {
		return "", errors.New("Windows winload.efi is not a valid PE executable")
	}
	defer file.Close()
	optional, ok := file.OptionalHeader.(*pe.OptionalHeader64)
	if !ok || file.FileHeader.Machine != pe.IMAGE_FILE_MACHINE_AMD64 || (optional.Subsystem != 10 && optional.Subsystem != 16) {
		return "", errors.New("only x64 UEFI Windows is supported")
	}
	resource := file.Section(".rsrc")
	if resource == nil || resource.Size > 8<<20 || uint64(resource.Offset)+uint64(resource.Size) > uint64(len(data)) {
		return "", errors.New("Windows loader version resource unavailable")
	}
	resourceData := data[resource.Offset : resource.Offset+resource.Size]
	var version string
	for offset := 0; offset+52 <= len(resourceData); offset += 4 {
		info := resourceData[offset:]
		if le.Uint32(info) != 0xfeef04bd || le.Uint32(info[4:]) != 0x10000 || offset < 36 ||
			!bytes.Contains(resourceData[offset-36:offset], []byte("V\x00S\x00_\x00V\x00E\x00R\x00S\x00I\x00O\x00N\x00_\x00I\x00N\x00F\x00O\x00\x00\x00")) {
			continue
		}
		major, minor, build, revision := le.Uint16(info[10:]), le.Uint16(info[8:]), le.Uint16(info[14:]), le.Uint16(info[12:])
		if major == 0 || build == 0 {
			continue
		}
		current := fmt.Sprintf("Windows %d.%d.%d.%d (x64)", major, minor, build, revision)
		if version != "" && version != current {
			return "", errors.New("ambiguous Windows loader version")
		}
		version = current
	}
	if version == "" {
		return "", errors.New("could not establish Windows loader version")
	}
	return version, nil
}

func cleanNTFSInfo(data []byte) error {
	for field, expected := range map[string]string{"Volume Flags:": "0x0000", "Volume Version:": "3.1"} {
		seen := 0
		for line := range strings.SplitSeq(string(data), "\n") {
			if value, ok := strings.CutPrefix(strings.TrimSpace(line), field); ok {
				seen++
				if strings.TrimSpace(value) != expected {
					return fmt.Errorf("unsafe NTFS %s %s; fully shut down Windows and check the volume there", field, strings.TrimSpace(value))
				}
			}
		}
		if seen != 1 {
			return fmt.Errorf("could not establish a unique NTFS %s", field)
		}
	}
	return nil
}

type restartPage struct {
	area     []byte
	geometry [8]int
	lsn      uint64
	clean    bool
}

func powerOfTwo(num int) bool { return num > 0 && num&(num-1) == 0 }

const journalPrefix = 64 << 10

func journalSize(info []byte) (int64, error) {
	var value string
	var dataAttribute bool
	for line := range strings.SplitSeq(string(info), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "Dumping attribute ") {
			dataAttribute = strings.HasPrefix(line, "Dumping attribute $DATA (")
			continue
		}
		if text, ok := strings.CutPrefix(line, "Data size:"); dataAttribute && ok {
			if value != "" {
				return 0, errors.New("ambiguous NTFS $LogFile length")
			}
			fields := strings.Fields(text)
			if len(fields) == 0 {
				return 0, errors.New("missing NTFS $LogFile length")
			}
			value = fields[0]
		}
	}
	size, err := strconv.ParseInt(value, 10, 64)
	if err != nil || size < journalPrefix || size > 256<<20 {
		return 0, errors.New("unverified or unsupported NTFS $LogFile size")
	}
	return size, nil
}

func checkJournalStream(reader io.Reader, size int64) error {
	if size < journalPrefix || size > 256<<20 {
		return errors.New("unverified or unsupported NTFS $LogFile size")
	}
	var data [journalPrefix]byte
	if _, err := io.ReadFull(reader, data[:]); err != nil {
		return err
	}
	empty := allByte(data[:], 0xff)
	if !empty {
		if err := cleanRestart(data[:], uint64(size)); err != nil {
			return err
		}
	}
	for remain := size - journalPrefix; remain > 0; {
		chunk := data[:min(int64(len(data)), remain)]
		if _, err := io.ReadFull(reader, chunk); err != nil {
			return err
		}
		if empty && !allByte(chunk, 0xff) {
			return errors.New("NTFS $LogFile is not entirely empty")
		}
		remain -= int64(len(chunk))
	}
	if count, err := reader.Read(data[:1]); count != 0 || !errors.Is(err, io.EOF) {
		return errors.New("NTFS $LogFile output exceeded its reported size")
	}
	return nil
}

func cleanJournal(data []byte) error {
	return checkJournalStream(bytes.NewReader(data), int64(len(data)))
}

func cleanRestart(data []byte, size uint64) error {
	pageSize := int(le.Uint32(data[16:]))
	if pageSize < 512 || pageSize > 32<<10 || !powerOfTwo(pageSize) {
		return errors.New("unrecognized NTFS $LogFile restart geometry")
	}
	first, err := parseRestart(data[:pageSize], size)
	if err != nil {
		return err
	}
	second, err := parseRestart(data[pageSize:2*pageSize], size)
	if err != nil {
		return err
	}
	if first.geometry != second.geometry || first.lsn == second.lsn && !bytes.Equal(first.area, second.area) {
		return errors.New("conflicting NTFS $LogFile restart pages")
	}
	if second.lsn > first.lsn {
		first = second
	}
	if !first.clean {
		return errors.New("NTFS $LogFile requires recovery; fully shut down Windows before retrying")
	}
	return nil
}

func parseRestart(page []byte, journalBytes uint64) (restartPage, error) {
	var result restartPage
	invalid := errors.New("malformed or unsupported NTFS 1.1 $LogFile restart page")
	if string(page[:4]) != "RSTR" || le.Uint64(page[8:]) != 0 || le.Uint32(page[16:]) != uint32(len(page)) || le.Uint16(page[26:]) != 1 || le.Uint16(page[28:]) != 1 {
		return result, invalid
	}
	usa, count, offset := int(le.Uint16(page[4:])), int(le.Uint16(page[6:])), int(le.Uint16(page[24:]))
	logPage := int(le.Uint32(page[20:]))
	if usa < 30 || usa%2 != 0 || count != 1+len(page)/512 || usa+2*count > 510 || offset < usa+2*count || offset%8 != 0 || offset+48 > 510 ||
		!powerOfTwo(logPage) || logPage < 512 || logPage > 64<<10 {
		return result, invalid
	}
	page = bytes.Clone(page)
	seq := le.Uint16(page[usa:])
	if seq == 0 || seq == 0xffff {
		return result, invalid
	}
	for index := 1; index < count; index++ {
		tail := index*512 - 2
		if le.Uint16(page[tail:]) != seq {
			return result, invalid
		}
		copy(page[tail:tail+2], page[usa+2*index:usa+2*index+2])
	}
	area := page[offset:]
	length, clientOffset := int(le.Uint16(area[20:])), int(le.Uint16(area[22:]))
	fileSize, lsnBits := le.Uint64(area[24:]), int(le.Uint32(area[16:]))
	header, dataAt := int(le.Uint16(area[36:])), int(le.Uint16(area[38:]))
	if length > len(area) || clientOffset < 48 || clientOffset%8 != 0 || offset+clientOffset > 510 || clientOffset+160 > length ||
		fileSize > journalBytes || journalBytes-fileSize >= uint64(logPage) || fileSize%uint64(logPage) != 0 || fileSize < uint64(2*len(page)+48*logPage) ||
		lsnBits != 67-bits.Len64(fileSize) || header < 48 || header%8 != 0 || dataAt < 40+2*(logPage/512+1) || dataAt%8 != 0 || dataAt+header > logPage {
		return result, invalid
	}
	clients, free, inUse, flags := le.Uint16(area[8:]), le.Uint16(area[10:]), le.Uint16(area[12:]), le.Uint16(area[14:])
	closed := free == 0 && inUse == 0xffff
	if clients != 1 || !(closed || free == 0xffff && inUse == 0) || flags&^uint16(3) != 0 {
		return result, invalid
	}
	client := area[clientOffset:]
	if le.Uint16(client[16:]) != 0xffff || le.Uint16(client[18:]) != 0xffff || le.Uint32(client[28:]) != 8 || string(client[32:40]) != "N\x00T\x00F\x00S\x00" {
		return result, invalid
	}
	lsn := le.Uint64(area)
	validLSN := func(value uint64) bool { return value < 1<<63 && (value<<lsnBits)>>(lsnBits-3) < fileSize }
	if !validLSN(lsn) || !closed && (!validLSN(le.Uint64(client)) || !validLSN(le.Uint64(client[8:])) || le.Uint64(client) > lsn || le.Uint64(client[8:]) > lsn) {
		return result, invalid
	}
	return restartPage{area[:length], [8]int{usa, offset, length, clientOffset, logPage, header, dataAt, int(fileSize)}, lsn, closed || flags&2 != 0}, nil
}
