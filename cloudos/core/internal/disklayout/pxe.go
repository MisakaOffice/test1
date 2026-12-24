package disklayout

import (
	"encoding/binary"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

const fetchRoot = "/run/live/rootfs/filesystem.squashfs"
const fetchMedium = "/run/live/medium"
const fetchOverlay = "/run/live/overlay"

func wholeReadOnlyLoop(status [232]byte) bool {
	const loopReadOnly = 1
	return binary.LittleEndian.Uint32(status[52:])&loopReadOnly != 0 &&
		binary.LittleEndian.Uint64(status[24:]) == 0 && binary.LittleEndian.Uint64(status[32:]) == 0
}

type loopFile struct {
	path, device   string
	mountID, inode uint64
	readOnly       bool
}

func (file loopFile) ramIdentity(medium mountEntry) string {
	if file.path != fetchMedium+"/live/filesystem.squashfs" || !file.readOnly || file.inode == 0 || file.mountID == 0 || file.mountID != medium.ID || file.device != medium.Number {
		return ""
	}
	return fmt.Sprintf("pxe:%s:%d:%d", file.device, file.mountID, file.inode)
}

func fetchBoot(cmdline string) bool {
	args := map[string]string{}
	for arg := range strings.FieldsSeq(cmdline) {
		key, value, _ := strings.Cut(arg, "=")
		switch key {
		case "boot", "ip", "cloudos.pxe", "fetch":
			if _, duplicate := args[key]; duplicate {
				return false
			}
			args[key] = value
		case "--":
			return false
		}
	}
	if args["boot"] != "live" || args["ip"] != "dhcp" || args["cloudos.pxe"] != "1" {
		return false
	}
	host, ok := strings.CutPrefix(args["fetch"], "http://")
	if !ok {
		return false
	}
	host, ok = strings.CutSuffix(host, ":9844/live/filesystem.squashfs")
	address, err := netip.ParseAddr(host)
	return ok && err == nil && address.Is4() && address.IsGlobalUnicast()
}

func readOnlyMount(options string) bool {
	list := strings.Split(options, ",")
	return slices.Contains(list, "ro") && !slices.Contains(list, "rw")
}

func fetchLayers(options string) bool {
	want := map[string]string{"lowerdir": fetchRoot, "upperdir": fetchOverlay + "/rw", "workdir": fetchOverlay + "/work"}
	for option := range strings.SplitSeq(options, ",") {
		key, value, _ := strings.Cut(option, "=")
		switch key {
		case "lowerdir", "upperdir", "workdir":
			if expect, ok := want[key]; !ok || strings.TrimSuffix(value, "/") != expect {
				return false
			}
			delete(want, key)
		}
	}
	return len(want) == 0
}

func livePath(path string) string {
	for _, prefix := range []string{"/usr/lib/live/mount/", "/lib/live/mount/"} {
		if suffix, ok := strings.CutPrefix(path, prefix); ok {
			return "/run/live/" + suffix
		}
	}
	return path
}

func fetchSource(cmdline string, mounts []mountEntry) (mountEntry, bool) {
	if !fetchBoot(cmdline) {
		return mountEntry{}, false
	}
	byPath := map[string]mountEntry{}
	for _, entry := range mounts {
		path := livePath(entry.Target)
		switch path {
		case "/", fetchMedium, fetchRoot, fetchOverlay:
			if _, duplicate := byPath[entry.Target]; duplicate || entry.ID == 0 || entry.Root != "/" || !deviceNumberPattern.MatchString(entry.Number) {
				return mountEntry{}, false
			}
			byPath[entry.Target] = entry
		default:
			if strings.HasPrefix(path, fetchMedium+"/") || strings.HasPrefix(path, fetchRoot+"/") || strings.HasPrefix(path, fetchOverlay+"/") {
				return mountEntry{}, false
			}
		}
	}
	for path, entry := range byPath {
		primary := byPath[livePath(path)]
		if entry.Filesystem != primary.Filesystem || entry.Number != primary.Number || entry.Source != primary.Source {
			return mountEntry{}, false
		}
		if livePath(path) == fetchRoot && (!readOnlyMount(entry.VFSOptions) || !readOnlyMount(entry.FSOptions)) {
			return mountEntry{}, false
		}
	}
	root, medium, source, upper := byPath["/"], byPath[fetchMedium], byPath[fetchRoot], byPath[fetchOverlay]
	if root.Filesystem != "overlay" || !fetchLayers(root.FSOptions) || medium.Filesystem != "ramfs" || medium.Source != "ram" || !strings.HasPrefix(medium.Number, "0:") || upper.Filesystem != "tmpfs" || !strings.HasPrefix(upper.Number, "0:") || upper.Number == medium.Number {
		return mountEntry{}, false
	}
	minor, loop := strings.CutPrefix(source.Number, "7:")
	if !loop || source.Source != "/dev/loop"+minor || source.Filesystem != "squashfs" {
		return mountEntry{}, false
	}
	return medium, true
}

func PXEInstallSource(cmdline, mountinfo string) string {
	var mounts []mountEntry
	for line := range strings.SplitSeq(mountinfo, "\n") {
		if line == "" {
			continue
		}
		left, right, ok := strings.Cut(line, " - ")
		fields, fs := strings.Fields(left), strings.Fields(right)
		if !ok || len(fields) < 6 || len(fs) < 3 {
			return ""
		}
		id, err := strconv.ParseUint(fields[0], 10, 64)
		if err != nil {
			return ""
		}
		mounts = append(mounts, mountEntry{ID: id, Number: fields[2], Root: fields[3], Target: fields[4], VFSOptions: fields[5], Filesystem: fs[0], Source: fs[1], FSOptions: fs[2]})
	}
	if _, ok := fetchSource(cmdline, mounts); ok {
		return fetchRoot
	}
	return ""
}
