package oscapture

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	media "clouddesktop/cloudos/core/internal/runtime"
)

const (
	lsblk      = "/usr/bin/lsblk"
	nativeQEMU = "/usr/bin/qemu-img"
)

type block struct {
	Path, Type, Fstype, Label, UUID, PartUUID, PTUUID, Serial, WWN string
	Number                                                         string   `json:"maj:min"`
	Sector                                                         int64    `json:"log-sec"`
	Size                                                           int64    `json:"size"`
	ReadOnly                                                       bool     `json:"ro"`
	Mounts                                                         []string `json:"mountpoints"`
	Children                                                       []block  `json:"children"`
}

type physical struct {
	block
	sequence string
	sysPath  string
}

type discovery struct {
	Disks  []block `json:"blockdevices"`
	medium string
}

type sourceEntry struct {
	System
	volume block
	disk   physical
}

type targetEntry struct {
	Target
	volume     block
	disk       physical
	portableID string
}

func scan(ctx context.Context) (discovery, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var state discovery
	cmdline, err := os.ReadFile("/proc/cmdline")
	if err != nil {
		return state, err
	}
	mounts, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return state, err
	}
	medium, err := liveMedium(string(cmdline), string(mounts))
	if err != nil {
		return state, err
	}
	data, err := toolOutput(ctx, 4<<20, lsblk, "--json", "--bytes", "--paths", "--tree", "--output", "PATH,TYPE,FSTYPE,LABEL,UUID,PARTUUID,PTUUID,SERIAL,WWN,MAJ:MIN,LOG-SEC,SIZE,RO,MOUNTPOINTS")
	if err != nil {
		return state, err
	}
	if err := json.Unmarshal(data, &state); err != nil || state.Disks == nil {
		return state, errors.Join(errors.New("could not read physical block inventory"), err)
	}
	if !slices.ContainsFunc(state.Disks, func(disk block) bool {
		if disk.Type == "rom" && disk.Number == medium {
			return knownPhysicalROM(disk)
		}
		parent, err := physicalDisk(disk)
		return err == nil && (disk.Number == medium || slices.ContainsFunc(disk.Children, func(child block) bool {
			_, err := partitionSysPath(parent, child)
			return err == nil && child.Number == medium
		}))
	}) {
		return state, errors.New("cannot identify the physical ISO carrier; capture will not write to any disk")
	}
	state.medium = medium
	return state, nil
}

func knownPhysicalROM(disk block) bool {
	path, err := sysPath(disk)
	return err == nil && strings.HasPrefix(path, "/sys/devices/") && !strings.HasPrefix(path, "/sys/devices/virtual/")
}

func sysPath(dev block) (string, error) {
	if !deviceNumber.MatchString(dev.Number) || !devicePath.MatchString(dev.Path) {
		return "", errors.New("invalid block node identity")
	}
	path, err := filepath.EvalSymlinks("/sys/dev/block/" + dev.Number)
	if err != nil || filepath.Base(path) != filepath.Base(dev.Path) || !strings.HasPrefix(path, "/sys/devices/") || strings.HasPrefix(path, "/sys/devices/virtual/") {
		return "", errors.New("not a verified physical block device")
	}
	return path, nil
}

func physicalDisk(dev block) (physical, error) {
	if dev.Type != "disk" || dev.Size <= 0 || (dev.Sector != 512 && dev.Sector != 4096) {
		return physical{}, errors.New("unknown physical disk geometry")
	}
	path, err := sysPath(dev)
	if err != nil {
		return physical{}, err
	}
	sequence, err := readSys(path, "diskseq")
	value, valueErr := strconv.ParseUint(sequence, 10, 64)
	if err != nil || valueErr != nil || value == 0 {
		return physical{}, errors.New("disk generation could not be established")
	}
	return physical{dev, sequence, path}, nil
}

func partitionSysPath(disk physical, volume block) (string, error) {
	if volume.Type != "part" || volume.Size <= 0 {
		return "", errors.New("not a physical partition")
	}
	path, err := sysPath(volume)
	if err != nil || filepath.Dir(path) != disk.sysPath {
		return "", errors.New("partition parent does not match physical disk")
	}
	return path, nil
}

func readSys(path, name string) (string, error) {
	data, err := os.ReadFile(filepath.Join(path, name))
	return strings.TrimSpace(string(data)), err
}

func sourceID(disk physical, volume block) string {
	identity, _ := json.Marshal([]any{disk.Path, disk.Number, disk.sequence, disk.Serial, disk.WWN, disk.PTUUID, disk.Size, disk.Sector,
		volume.Path, volume.Number, volume.PartUUID, volume.UUID, volume.Size})
	return fmt.Sprintf("source-%x", sha256.Sum256(identity))
}

func sourceCandidates(state discovery) []sourceEntry {
	entries := []sourceEntry{}
	for _, row := range state.Disks {
		disk, err := physicalDisk(row)
		if err != nil || diskOnMedium(disk, state.medium) {
			continue
		}
		for _, volume := range row.Children {
			if _, err := partitionSysPath(disk, volume); err != nil {
				continue
			}
			kind := ""
			switch strings.ToLower(volume.Fstype) {
			case "ntfs", "bitlocker":
				kind = "windows"
			case "ext4":
				kind = "linux"
			default:
				continue
			}
			system := System{ID: sourceID(disk, volume), Kind: kind, Label: volume.Label, Device: volume.Path, Disk: disk.Path,
				Filesystem: strings.ToLower(volume.Fstype), SizeBytes: volume.Size, diskNumber: disk.Number}
			entries = append(entries, sourceEntry{system, volume, disk})
		}
	}
	return entries
}

func diskOnMedium(disk physical, medium string) bool {
	return disk.Number == medium || slices.ContainsFunc(disk.Children, func(child block) bool { return child.Number == medium })
}

func targets(ctx context.Context, state discovery) ([]targetEntry, error) {
	devices, err := media.ListPortableDevices(ctx)
	if err != nil {
		return nil, err
	}
	entries := []targetEntry{}
	for _, listed := range devices {
		var found []targetEntry
		for _, row := range state.Disks {
			disk, err := physicalDisk(row)
			if err != nil || diskOnMedium(disk, state.medium) {
				continue
			}
			for _, volume := range append(slices.Clone(row.Children), row) {
				if volume.Path != listed.Path || volume.Number != listed.MajorMinor || volume.Size <= 0 || uint64(volume.Size) != listed.SizeBytes || volume.Fstype != listed.Filesystem {
					continue
				}
				if volume.Type == "part" {
					if _, err := partitionSysPath(disk, volume); err != nil {
						continue
					}
				} else if len(row.Children) != 0 || volume.Number != disk.Number {
					continue
				}
				identity := fmt.Sprintf("%s\x00%s\x00%d\x00%d", listed.ID, disk.sequence, disk.Size, disk.Sector)
				item := Target{ID: fmt.Sprintf("target-%x", sha256.Sum256([]byte(identity))), Label: listed.Label, Device: volume.Path, Disk: disk.Path, Filesystem: listed.Filesystem, SizeBytes: volume.Size,
					CanExport: true, diskNumber: disk.Number}
				switch {
				case disk.ReadOnly || volume.ReadOnly:
					item.Reason = "destination block device is read-only"
				case item.Filesystem == "vfat":
					item.Reason = "FAT32 cannot hold the capture workspace; use NTFS, exFAT, or ext4"
				default:
					if err := idleDisk(disk, ""); err != nil {
						item.Reason = err.Error()
					}
				}
				item.CanExport = item.Reason == ""
				found = append(found, targetEntry{item, volume, disk, listed.ID})
			}
		}
		if len(found) == 1 {
			entries = append(entries, found[0])
		}
	}
	return entries, ctx.Err()
}

func List(ctx context.Context) (Inventory, error) {
	inventory := Inventory{Systems: []System{}, Targets: []Target{}}
	state, err := scan(ctx)
	if err != nil {
		return inventory, err
	}
	destinations, err := targets(ctx, state)
	if err != nil {
		return inventory, err
	}
	for _, object := range destinations {
		inventory.Targets = append(inventory.Targets, object.Target)
	}
	for _, candidate := range sourceCandidates(state) {
		timeout, stop := context.WithTimeout(ctx, 35*time.Second)
		entry, detected := detectSystem(timeout, candidate)
		stop()
		if detected {
			inventory.Systems = append(inventory.Systems, entry)
		}
	}
	return inventory, ctx.Err()
}

func Export(ctx context.Context, request Request) (Result, error) {
	var result Result
	name, err := exportName(request.Name)
	if err != nil {
		return result, err
	}
	state, err := scan(ctx)
	if err != nil {
		return result, err
	}
	var source sourceEntry
	var sourceCount int
	for _, candidate := range sourceCandidates(state) {
		if candidate.ID == request.SourceID {
			source = candidate
			sourceCount++
		}
	}
	if sourceCount != 1 {
		return result, errors.New("selected source is missing, ambiguous, or was replaced; list again")
	}
	if source.Kind != "windows" {
		return result, errors.New("Linux is discovery-only; capture requires Windows")
	}
	destinations, err := targets(ctx, state)
	if err != nil {
		return result, err
	}
	var target targetEntry
	for _, candidate := range destinations {
		if candidate.ID == request.TargetID {
			target = candidate
			break
		}
	}
	if target.ID == "" {
		return result, errors.New("selected target is missing, ambiguous, or was replaced; list again")
	}
	source.CanExport = true
	peak, err := checkSelection(source.System, target.Target)
	if err != nil {
		return result, err
	}
	if err := captureTools(); err != nil {
		return result, err
	}
	report(request.Progress, "prepare", 0, 1)
	probeCtx, stop := context.WithTimeout(ctx, 45*time.Second)
	pin, _, err := pinWindows(probeCtx, source)
	stop()
	if err != nil {
		return result, err
	}
	defer pin.close()
	if err := pin.recheck(source); err != nil {
		return result, err
	}
	targetLock, err := openBlock(target.disk.block, false)
	if err != nil {
		return result, err
	}
	defer targetLock.Close()
	if target.disk.Number != target.volume.Number {
		if err := syscall.Flock(int(targetLock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			return result, fmt.Errorf("another capture holds the target physical disk: %w", err)
		}
	}
	if err := verifyDiskFD(targetLock, target.disk); err != nil {
		return result, err
	}
	checkCtx, stop := context.WithTimeout(ctx, 45*time.Second)
	err = checkDestination(checkCtx, target)
	stop()
	if err != nil {
		return result, err
	}
	err = media.WithPortableOutput(ctx, target.portableID, name, peak, func(destination string) error {
		if err := verifyDiskFD(targetLock, target.disk); err != nil {
			return err
		}
		if err := idleDisk(target.disk, target.volume.Number); err != nil {
			return err
		}
		if err := pin.recheck(source); err != nil {
			return err
		}
		report(request.Progress, "prepare", 1, 1)
		manifest, err := buildBundle(ctx, destination, pin.volume, source.SizeBytes, nativeQEMU, request.Progress)
		if err != nil {
			return err
		}
		if err := pin.recheck(source); err != nil {
			return err
		}
		if err := verifyDiskFD(targetLock, target.disk); err != nil {
			return err
		}
		if err := idleDisk(target.disk, target.volume.Number); err != nil {
			return err
		}
		result = Result{Event: "result", Name: name, SourceID: source.ID, TargetID: target.ID, Kind: "windows", Manifest: manifest}
		return nil
	})
	if err != nil {
		return Result{}, err
	}
	return result, nil
}

func captureTools() error {
	for _, path := range []string{nativeQEMU, ntfsCat, ntfsInfo, ntfsProbe, ntfsList} {
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
			return fmt.Errorf("capture dependency missing: %s", path)
		}
	}
	return nil
}

func verifyGeneration(disk physical) error {
	current, err := physicalDisk(disk.block)
	if err != nil || current.sequence != disk.sequence || current.sysPath != disk.sysPath {
		return errors.New("physical disk was disconnected or replaced")
	}
	sectors, err := readSys(disk.sysPath, "size")
	if err != nil || sectors != strconv.FormatInt(disk.Size/512, 10) {
		return errors.New("physical disk capacity changed")
	}
	return nil
}

var mountEscape = strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)

func idleDisk(disk physical, allowedVolume string) error {
	if err := verifyGeneration(disk); err != nil {
		return err
	}
	all := map[string]bool{disk.Number: true}
	paths := map[string]bool{disk.Path: true}
	children, err := os.ReadDir(disk.sysPath)
	if err != nil {
		return err
	}
	for _, child := range children {
		if !child.IsDir() {
			continue
		}
		path := filepath.Join(disk.sysPath, child.Name())
		if _, err := os.Stat(filepath.Join(path, "partition")); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		number, err := readSys(path, "dev")
		if err != nil || !deviceNumber.MatchString(number) {
			return errors.New("cannot verify all partitions on physical disk")
		}
		all[number], paths["/dev/"+child.Name()] = true, true
	}
	for number := range all {
		holders, err := os.ReadDir("/sys/dev/block/" + number + "/holders")
		if err != nil || len(holders) != 0 {
			return errors.New("physical disk has an active stacked block-device holder")
		}
	}
	for _, table := range []string{"/proc/self/mountinfo", "/proc/1/mountinfo"} {
		data, err := os.ReadFile(table)
		if err != nil {
			return err
		}
		for line := range strings.SplitSeq(string(data), "\n") {
			if line == "" {
				continue
			}
			left, right, ok := strings.Cut(line, " - ")
			fields, fs := strings.Fields(left), strings.Fields(right)
			if !ok || len(fields) < 6 || len(fs) < 3 {
				return errors.New("cannot verify physical disk mounts")
			}
			number := fields[2]
			if strings.HasPrefix(fs[1], "/dev/") && !all[number] {
				if candidate, err := blockDeviceNumber(mountEscape.Replace(fs[1])); err == nil {
					number = candidate
				}
			}
			if number != allowedVolume && (all[number] || paths[mountEscape.Replace(fs[1])]) {
				return errors.New("a partition on the physical disk is mounted; unmount it first")
			}
		}
	}
	swaps, err := os.ReadFile("/proc/swaps")
	if err != nil {
		return err
	}
	for _, line := range strings.Split(string(swaps), "\n")[1:] {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		number, err := blockDeviceNumber(mountEscape.Replace(fields[0]))
		if (err == nil && all[number]) || paths[mountEscape.Replace(fields[0])] {
			return errors.New("physical disk contains active swap")
		}
	}
	return nil
}

func deviceNum(raw uint64) string {
	major := (raw >> 8 & 0xfff) | (raw >> 32 &^ 0xfff)
	minor := (raw & 0xff) | (raw >> 12 &^ 0xff)
	return fmt.Sprintf("%d:%d", major, minor)
}

func blockDeviceNumber(path string) (string, error) {
	var stat syscall.Stat_t
	if err := syscall.Stat(path, &stat); err != nil {
		return "", err
	}
	if stat.Mode&syscall.S_IFMT != syscall.S_IFBLK {
		return "", errors.New("not a block node")
	}
	return deviceNum(stat.Rdev), nil
}
