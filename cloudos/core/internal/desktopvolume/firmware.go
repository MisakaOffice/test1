package desktopvolume

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf16"
)

type partition struct {
	Number         uint32
	Start, Sectors uint64
	UUID           string
}

type readVariable func(string) ([]byte, error)

type bootLayout struct{ order, cloud, windows string }

func checkBoot(profile Profile, esp partition, read readVariable, expectedNext *uint16) (bootLayout, error) {
	if err := profile.validate(); err != nil {
		return bootLayout{}, err
	}
	cloud, _ := strconv.ParseUint(profile.CloudBoot, 16, 16)
	windows, _ := strconv.ParseUint(profile.WindowsBoot, 16, 16)
	current, err := read("BootCurrent")
	if err != nil || len(current) != 2 || uint64(binary.LittleEndian.Uint16(current)) != cloud {
		return bootLayout{}, errors.New("registered optical entry must be BootCurrent")
	}
	order, err := read("BootOrder")
	if err != nil || len(order) < 2 || len(order)%2 != 0 || uint64(binary.LittleEndian.Uint16(order)) != cloud {
		return bootLayout{}, errors.New("registered optical entry must be first in BootOrder")
	}
	seen := make(map[uint16]bool)
	for index := 0; index < len(order); index += 2 {
		number := binary.LittleEndian.Uint16(order[index:])
		if seen[number] {
			return bootLayout{}, errors.New("duplicate entry in BootOrder")
		}
		seen[number] = true
	}
	next, err := read("BootNext")
	if expectedNext == nil {
		if !errors.Is(err, os.ErrNotExist) {
			return bootLayout{}, errors.New("cannot confirm absence of BootNext")
		}
	} else if err != nil || len(next) != 2 || binary.LittleEndian.Uint16(next) != *expectedNext {
		return bootLayout{}, errors.New("BootNext readback does not match the registered Windows entry")
	}
	cloudOption, err := read(fmt.Sprintf("Boot%04X", cloud))
	if err != nil || !verifyBootOption(cloudOption, nil) {
		return bootLayout{}, errors.New("registered CloudOS Boot#### is not an active VMware optical entry")
	}
	winOption, err := read(fmt.Sprintf("Boot%04X", windows))
	if err != nil || !verifyBootOption(winOption, &esp) {
		return bootLayout{}, errors.New("registered Windows Boot#### does not target the enrolled ESP and Microsoft loader")
	}
	return bootLayout{string(order), string(cloudOption), string(winOption)}, nil
}

func scheduleBoot(profile Profile, esp partition, read readVariable, setNext func(uint16) error) error {
	before, err := checkBoot(profile, esp, read, nil)
	if err != nil {
		return err
	}
	windows, _ := strconv.ParseUint(profile.WindowsBoot, 16, 16)
	next := uint16(windows)
	if err := setNext(next); err != nil {
		return fmt.Errorf("set Windows BootNext: %w", err)
	}
	after, err := checkBoot(profile, esp, read, &next)
	if err != nil {
		return fmt.Errorf("BootNext was requested but could not be verified; do not reboot: %w", err)
	}
	if before != after {
		return errors.New("firmware layout changed while scheduling BootNext; do not reboot")
	}
	return nil
}

var opticalLabel = regexp.MustCompile(`(?i)^EFI VMware Virtual (?:[a-z0-9]+ )?CDROM Drive(?: \([^()]+\))?$`)

func verifyBootOption(data []byte, esp *partition) bool {
	if len(data) < 12 || binary.LittleEndian.Uint32(data)&1 == 0 {
		return false
	}
	length := int(binary.LittleEndian.Uint16(data[4:]))
	label, rest, ok := takeUTF16(data[6:])
	if !ok || len(rest) < length || (esp == nil && !opticalLabel.MatchString(label)) {
		return false
	}
	var hd, file, optical bool
	for path := rest[:length]; len(path) >= 4; {
		size := int(binary.LittleEndian.Uint16(path[2:]))
		if size < 4 || size > len(path) {
			return false
		}
		body := path[4:size]
		switch [2]byte{path[0], path[1]} {
		case [2]byte{127, 255}:
			return size == 4 && size == len(path) && (esp == nil && optical || esp != nil && hd && file)
		case [2]byte{4, 1}:
			if esp == nil || hd || len(body) != 38 || body[36] != 2 || body[37] != 2 ||
				binary.LittleEndian.Uint32(body) != esp.Number || binary.LittleEndian.Uint64(body[4:]) != esp.Start ||
				binary.LittleEndian.Uint64(body[12:]) != esp.Sectors || !strings.EqualFold(gptUUID(body[20:36]), esp.UUID) {
				return false
			}
			hd = true
		case [2]byte{4, 4}:
			loader, extra, valid := takeUTF16(body)
			if esp == nil || !hd || file || !valid || len(extra) != 0 || !strings.EqualFold(loader, `\EFI\Microsoft\Boot\bootmgfw.efi`) {
				return false
			}
			file = true
		case [2]byte{4, 2}, [2]byte{3, 1}, [2]byte{3, 2}, [2]byte{3, 18}:
			if esp == nil {
				optical = true
			} else if hd || path[0] == 4 {
				return false
			}
		default:
			if hd || path[0] != 1 && path[0] != 2 {
				return false
			}
		}
		path = path[size:]
	}
	return false
}

func takeUTF16(data []byte) (string, []byte, bool) {
	var text []uint16
	for len(data) >= 2 {
		letter := binary.LittleEndian.Uint16(data)
		data = data[2:]
		if letter == 0 {
			return string(utf16.Decode(text)), data, true
		}
		text = append(text, letter)
	}
	return "", nil, false
}

func gptUUID(data []byte) string {
	return fmt.Sprintf("%08x-%04x-%04x-%x-%x", binary.LittleEndian.Uint32(data), binary.LittleEndian.Uint16(data[4:]),
		binary.LittleEndian.Uint16(data[6:]), data[8:10], data[10:16])
}
