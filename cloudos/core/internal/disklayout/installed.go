package disklayout

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path"
	"regexp"
	"strings"
)

type Identity struct {
	DiskGUID      string `json:"diskGuid"`
	ESPPARTUUID   string `json:"espPartuuid"`
	CloudPARTUUID string `json:"cloudPartuuid"`
	CachePARTUUID string `json:"cachePartuuid"`
}

type Mounts struct {
	ESP   string `json:"esp"`
	Cloud string `json:"cloud"`
	Cache string `json:"cache"`
}

const blockColumns = "NAME,TYPE,MAJ:MIN,RM,HOTPLUG,RO,TRAN,PTTYPE,PTUUID,PARTTYPE,PARTUUID,FSTYPE,LOG-SEC,START,SIZE"
const mountColumns = "ID,TARGET,SOURCE,FSTYPE,FSROOT,MAJ:MIN,VFS-OPTIONS,FS-OPTIONS"
const gptEntryBytes = 128 * 128
const registrationRelative = "etc/tci/native-vhdx.json"
const registryRelative = "var/lib/cloudos/userdisk"
const controlRelative = "CloudOS/Control"

var guidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
var deviceNumberPattern = regexp.MustCompile(`^(0|[1-9][0-9]*):(0|[1-9][0-9]*)$`)

var ErrCacheReadOnly = errors.New("WINCACHE is mounted read-only; Windows must replay its NTFS journal once")

type blockLocation struct {
	path      string
	partition int
}

type installedInspector struct {
	run          func(context.Context, string, ...string) ([]byte, error)
	block        func(number string, partition bool) (blockLocation, error)
	mountID      func(string) (uint64, error)
	sourceDevice func(string) (string, error)
	partition    func(context.Context, blockDevice) error
}

type blockDevice struct {
	Name        string          `json:"name"`
	Type        string          `json:"type"`
	Number      string          `json:"maj:min"`
	Removable   json.RawMessage `json:"rm"`
	Hotplug     json.RawMessage `json:"hotplug"`
	ReadOnly    json.RawMessage `json:"ro"`
	Transport   string          `json:"tran"`
	TableType   string          `json:"pttype"`
	TableGUID   string          `json:"ptuuid"`
	PartType    string          `json:"parttype"`
	PartGUID    string          `json:"partuuid"`
	Filesystem  string          `json:"fstype"`
	SectorBytes uint64          `json:"log-sec"`
	Start512    uint64          `json:"start"`
	SizeBytes   uint64          `json:"size"`
	Children    []blockDevice   `json:"children"`
}

type mountEntry struct {
	ID         uint64 `json:"id"`
	Target     string `json:"target"`
	Source     string `json:"source"`
	Filesystem string `json:"fstype"`
	Root       string `json:"fsroot"`
	Number     string `json:"maj:min"`
	VFSOptions string `json:"vfs-options"`
	FSOptions  string `json:"fs-options"`
}

func validateInstalled(ctx context.Context, mounts Mounts, expected Identity, probe installedInspector) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !validRegistration(mounts, expected) {
		return errors.New("invalid installed disk registration: need distinct absolute mount paths and distinct nonzero GPT GUIDs")
	}
	devices, err := probe.blockDevices(ctx)
	if err != nil {
		return err
	}
	disk, err := matchInstalledDisk(devices, expected, probe.block)
	if err != nil {
		return err
	}
	for _, part := range disk.Children {
		if err := probe.partition(ctx, part); err != nil {
			return fmt.Errorf("probe registered partition %s: %w", part.Number, err)
		}
	}
	table, err := probe.mountTable(ctx)
	if err != nil {
		return err
	}
	if err := verifyInstalledMounts(table, disk, mounts, probe); err != nil {
		return err
	}
	return ctx.Err()
}

func (probe installedInspector) blockDevices(ctx context.Context) ([]blockDevice, error) {
	data, err := probe.run(ctx, "lsblk", "--all", "--json", "--bytes", "--tree", "--output", blockColumns)
	if err != nil {
		return nil, fmt.Errorf("inspect block devices: %w", err)
	}
	var response struct {
		Devices []blockDevice `json:"blockdevices"`
	}
	if err = json.Unmarshal(data, &response); err != nil {
		return nil, fmt.Errorf("decode block devices: %w", err)
	}
	if response.Devices == nil {
		return nil, errors.New("missing block device inventory")
	}
	return response.Devices, nil
}

func (probe installedInspector) mountTable(ctx context.Context) ([]mountEntry, error) {
	data, err := probe.run(ctx, "findmnt", "--kernel", "--list", "--all", "--json", "--nofsroot", "--output", mountColumns)
	if err != nil {
		return nil, fmt.Errorf("inspect mounted filesystems: %w", err)
	}
	var response struct {
		Filesystems []mountEntry `json:"filesystems"`
	}
	if err = json.Unmarshal(data, &response); err != nil {
		return nil, fmt.Errorf("decode mounted filesystems: %w", err)
	}
	if len(response.Filesystems) == 0 {
		return nil, errors.New("missing kernel mount inventory")
	}
	return response.Filesystems, nil
}

func validRegistration(mounts Mounts, identity Identity) bool {
	paths := make(map[string]bool)
	for _, target := range []string{mounts.ESP, mounts.Cloud, mounts.Cache} {
		if !cleanAbsolutePath(target) || paths[target] {
			return false
		}
		paths[target] = true
	}
	guids := make(map[string]bool)
	for _, guid := range []string{identity.DiskGUID, identity.ESPPARTUUID, identity.CloudPARTUUID, identity.CachePARTUUID} {
		guid = strings.ToLower(guid)
		if !validGUID(guid) || guids[guid] {
			return false
		}
		guids[guid] = true
	}
	return true
}

func validGUID(guid string) bool {
	return guid != "00000000-0000-0000-0000-000000000000" && guidPattern.MatchString(guid)
}

func cleanAbsolutePath(target string) bool {
	return path.IsAbs(target) && path.Clean(target) == target && !strings.ContainsAny(target, "\x00\n\r")
}

func (device blockDevice) localWritableDisk() bool {
	return InstallDiskCandidate(device.Type, device.Number, device.Transport, device.Removable, device.Hotplug, device.ReadOnly)
}

func InstallDiskCandidate(kind, number, transport string, removable, hotplug, readOnly json.RawMessage) bool {
	if kind != "disk" || !deviceNumberPattern.MatchString(number) ||
		!explicitlyFalse(removable) || !explicitlyFalse(hotplug) || !explicitlyFalse(readOnly) {
		return false
	}
	switch transport {
	case "nvme", "sata", "ata", "sas":
		return true
	default:
		return false
	}
}

func explicitlyFalse(value json.RawMessage) bool {
	switch string(value) {
	case `false`, `0`, `"0"`:
		return true
	default:
		return false
	}
}

func localSysfsPath(devicePath string) bool {
	return strings.HasPrefix(devicePath, "/sys/devices/") && !strings.HasPrefix(devicePath, "/sys/devices/virtual/")
}

func (part blockDevice) reportsParentGPT(disk blockDevice) bool {
	return part.TableType == "" && part.TableGUID == "" ||
		part.TableType == "gpt" && disk.TableType == "gpt" && strings.EqualFold(part.TableGUID, disk.TableGUID)
}

func matchInstalledDisk(devices []blockDevice, expected Identity, sysfs func(string, bool) (blockLocation, error)) (blockDevice, error) {
	var disk *blockDevice
	for index := range devices {
		if devices[index].Type == "disk" && strings.EqualFold(devices[index].TableGUID, expected.DiskGUID) {
			disk = &devices[index]
			break
		}
	}
	if disk == nil {
		return blockDevice{}, fmt.Errorf("registered GPT disk %s was not found", expected.DiskGUID)
	}
	if !disk.localWritableDisk() || disk.TableType != "gpt" || disk.Filesystem != "" || len(disk.Children) != 4 {
		return blockDevice{}, errors.New("registered disk is not a local writable GPT disk with exactly four partitions")
	}
	location, err := sysfs(disk.Number, false)
	if err != nil {
		return blockDevice{}, fmt.Errorf("verify registered disk in sysfs: %w", err)
	}
	if !localSysfsPath(location.path) || location.partition != 0 {
		return blockDevice{}, errors.New("registered disk is not a local physical device")
	}
	var partitions [4]blockDevice
	for _, part := range disk.Children {
		if part.Type != "part" || !deviceNumberPattern.MatchString(part.Number) || len(part.Children) != 0 || !part.reportsParentGPT(*disk) || !validGUID(part.PartGUID) {
			return blockDevice{}, errors.New("registered disk contains an unknown or stacked partition layout")
		}
		actual, err := sysfs(part.Number, true)
		if err != nil {
			return blockDevice{}, fmt.Errorf("verify partition %s in sysfs: %w", part.Number, err)
		}
		if path.Dir(actual.path) != location.path || actual.partition < 1 || actual.partition > len(partitions) || partitions[actual.partition-1].Number != "" {
			return blockDevice{}, errors.New("partition numbers or physical parent disk do not match")
		}
		partitions[actual.partition-1] = part
	}
	ordered := *disk
	ordered.Children = partitions[:]
	if err := verifyPartitionLayout(ordered, expected); err != nil {
		return blockDevice{}, err
	}
	if err := verifyUniqueDevices(devices, ordered); err != nil {
		return blockDevice{}, err
	}
	return ordered, nil
}

func verifyPartitionLayout(disk blockDevice, expected Identity) error {
	sector := disk.SectorBytes
	if !validSectorSize(sector) || disk.SizeBytes < gptEntryBytes*2+sector*3 || disk.SizeBytes%sector != 0 {
		return errors.New("registered disk has unsupported sector size or capacity")
	}
	end := uint64(gptEntryBytes) + sector*2
	limit := disk.SizeBytes - gptEntryBytes - sector
	for index, wanted := range [4]struct {
		partType, filesystem, uuid string
		minBytes                   uint64
	}{
		{espType, "vfat", expected.ESPPARTUUID, espSize},
		{msrType, "", "", msrSize},
		{cloudType, "ext4", expected.CloudPARTUUID, cloudRootReserve},
		{cacheType, "ntfs", expected.CachePARTUUID, cacheSystemReserve},
	} {
		part := disk.Children[index]
		if !strings.EqualFold(part.PartType, wanted.partType) || part.Filesystem != wanted.filesystem ||
			(wanted.uuid != "" && !strings.EqualFold(part.PartGUID, wanted.uuid)) {
			return fmt.Errorf("partition %d GPT type, PARTUUID or filesystem does not match the registered layout", index+1)
		}
		if part.Start512 > math.MaxUint64/512 || part.SizeBytes < wanted.minBytes || part.SizeBytes%sector != 0 ||
			(wanted.partType == msrType && part.SizeBytes != msrSize) || (wanted.partType == cacheType && !explicitlyFalse(part.ReadOnly)) {
			return fmt.Errorf("partition %d has invalid geometry, insufficient capacity or a read-only cache device", index+1)
		}
		start := part.Start512 * 512
		if start%sector != 0 || start < end || start > limit || part.SizeBytes > limit-start {
			return fmt.Errorf("partition %d overlaps another partition or lies outside the usable GPT area", index+1)
		}
		end = start + part.SizeBytes
	}
	return nil
}

func verifyUniqueDevices(devices []blockDevice, disk blockDevice) error {
	guids := map[string]int{strings.ToLower(disk.TableGUID): 0}
	numbers := map[string]int{disk.Number: 0}
	for _, part := range disk.Children {
		guids[strings.ToLower(part.PartGUID)] = 0
		numbers[part.Number] = 0
	}
	var visit func([]blockDevice)
	visit = func(nodes []blockDevice) {
		for _, node := range nodes {
			var guid string
			switch node.Type {
			case "disk", "rom":
				guid = strings.ToLower(node.TableGUID)
			case "part":
				guid = strings.ToLower(node.PartGUID)
			}
			if _, tracked := guids[guid]; tracked {
				guids[guid]++
			}
			if _, tracked := numbers[node.Number]; tracked {
				numbers[node.Number]++
			}
			visit(node.Children)
		}
	}
	visit(devices)
	for guid, count := range guids {
		if count != 1 {
			return fmt.Errorf("ambiguous GPT GUID %s appears %d times", guid, count)
		}
	}
	for number, count := range numbers {
		if count != 1 {
			return fmt.Errorf("ambiguous block device %s appears %d times", number, count)
		}
	}
	return nil
}

func verifyInstalledMounts(table []mountEntry, disk blockDevice, mounts Mounts, probe installedInspector) error {
	cacheDevice := disk.Children[3].Number
	registration := path.Join(mounts.Cloud, registrationRelative)
	registry := path.Join(mounts.Cloud, registryRelative)
	cacheReadOnly := false
	for _, entry := range table {
		if entry.Number == disk.Number || entry.Number == disk.Children[1].Number {
			return errors.New("the whole disk or its reserved MSR partition is mounted")
		}
		if strings.HasPrefix(entry.Target, mounts.ESP+"/") || strings.HasPrefix(entry.Target, mounts.Cache+"/") {
			return fmt.Errorf("unexpected nested mount %q under ESP or cache", entry.Target)
		}
		if strings.HasPrefix(entry.Target, strings.TrimSuffix(mounts.Cloud, "/")+"/") && entry.Target != mounts.Cloud &&
			(mountOverlaps(entry.Target, registration) || mountOverlaps(entry.Target, registry)) {
			return fmt.Errorf("mount %q covers the registered CloudOS configuration or personal-disk registry", entry.Target)
		}
		if entry.Target != mounts.Cache && (entry.Filesystem == "fuseblk" || strings.HasPrefix(entry.Filesystem, "fuse.")) && strings.HasPrefix(entry.Source, "/dev/") {
			number, err := probe.sourceDevice(entry.Source)
			if err != nil || number == cacheDevice {
				return fmt.Errorf("ambiguous or duplicate userspace block mount at %q", entry.Target)
			}
		}
	}
	for _, wanted := range []struct {
		role, target string
		part         blockDevice
	}{
		{"ESP", mounts.ESP, disk.Children[0]},
		{"CloudOS root", mounts.Cloud, disk.Children[2]},
		{"cache", mounts.Cache, disk.Children[3]},
	} {
		var entry mountEntry
		var err error
		if wanted.role == "cache" {
			entry, err = installedCapacityCacheMount(table, wanted.target, wanted.part.Number, probe.sourceDevice)
			if err == nil && entry.ID == 0 {
				err = errors.New("missing registered cache mount")
			}
			if err == nil {
				for _, other := range table {
					if other.Target != wanted.target && (other.Number == wanted.part.Number || other.Number == entry.Number) {
						err = fmt.Errorf("cache is also mounted at %q", other.Target)
						break
					}
				}
			}
		} else {
			entry, err = exactMount(table, wanted.target, wanted.part.Number)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", wanted.role, err)
		}
		if wanted.role == "cache" {
			if !safeWritableOptions(entry.VFSOptions) || !safeWritableOptions(entry.FSOptions) {
				if !readOnlyFallback(entry.VFSOptions) && !readOnlyFallback(entry.FSOptions) {
					return errors.New("cache must be mounted read-write without forcing NTFS recovery")
				}
				cacheReadOnly = true
			}
		} else if entry.Filesystem != wanted.part.Filesystem {
			return fmt.Errorf("%s at %q is not mounted as %s", wanted.role, wanted.target, wanted.part.Filesystem)
		}
		visible, err := probe.mountID(wanted.target)
		if err != nil {
			return fmt.Errorf("resolve visible %s mount: %w", wanted.role, err)
		}
		if entry.ID == 0 || entry.ID != visible {
			return fmt.Errorf("visible %s mount at %q does not match the inspected mount", wanted.role, wanted.target)
		}
	}
	if cacheReadOnly {
		return ErrCacheReadOnly
	}
	return nil
}

func mountOverlaps(left, right string) bool {
	return left == right || strings.HasPrefix(left, right+"/") || strings.HasPrefix(right, left+"/")
}

func exactMount(table []mountEntry, target, number string) (mountEntry, error) {
	var match mountEntry
	count := 0
	for _, entry := range table {
		if entry.Target == target {
			match = entry
			count++
		} else if entry.Number == number {
			return mountEntry{}, fmt.Errorf("device %s is also mounted at %q", number, entry.Target)
		}
	}
	if count != 1 || match.Number != number || match.Root != "/" {
		return mountEntry{}, fmt.Errorf("%q is not a unique, exact mount of registered device %s", target, number)
	}
	return match, nil
}

func safeWritableOptions(options string) bool {
	writable := false
	for option := range strings.SplitSeq(options, ",") {
		switch option {
		case "rw":
			writable = true
		case "ro", "force", "remove_hiberfile":
			return false
		}
	}
	return writable
}

func readOnlyFallback(options string) bool {
	readOnly := false
	for option := range strings.SplitSeq(options, ",") {
		switch option {
		case "ro":
			readOnly = true
		case "force", "remove_hiberfile":
			return false
		}
	}
	return readOnly
}
