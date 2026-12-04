package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type ImportMediaDevice struct {
	ID         string `json:"id"`
	Label      string `json:"label"`
	Filesystem string `json:"filesystem"`
	SizeBytes  uint64 `json:"sizeBytes"`
	Path       string `json:"-"`
	MajorMinor string `json:"-"`
	diskNumber string
	diskSeq    string
}

const importMediaColumns = "NAME,PATH,TYPE,RM,TRAN,SIZE,FSTYPE,LABEL,UUID,PARTUUID,PTUUID,SERIAL,WWN,MAJ:MIN,MOUNTPOINT,MOUNTPOINTS"

var (
	readImportMediaSysfs = os.ReadFile
	importMediaDevPath   = regexp.MustCompile(`^/dev/[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)
	importMediaDevNumber = regexp.MustCompile(`^[0-9]+:[0-9]+$`)
)

type importMediaBlockDevice struct {
	Name       string                   `json:"name"`
	Path       string                   `json:"path"`
	Type       string                   `json:"type"`
	Removable  json.RawMessage          `json:"rm"`
	Transport  string                   `json:"tran"`
	Size       json.Number              `json:"size"`
	Filesystem string                   `json:"fstype"`
	Label      string                   `json:"label"`
	UUID       string                   `json:"uuid"`
	PartUUID   string                   `json:"partuuid"`
	TableUUID  string                   `json:"ptuuid"`
	Serial     string                   `json:"serial"`
	WWN        string                   `json:"wwn"`
	MajorMinor string                   `json:"maj:min"`
	MountPoint string                   `json:"mountpoint"`
	Mounts     importMediaMountPoints   `json:"mountpoints"`
	Children   []importMediaBlockDevice `json:"children"`
}

type importMediaMountPoints []string

func (mounts *importMediaMountPoints) UnmarshalJSON(data []byte) error {
	var list []string
	if err := json.Unmarshal(data, &list); err != nil {
		var text string
		if err := json.Unmarshal(data, &text); err != nil {
			return err
		}
		list = strings.Split(text, "\n")
	}
	*mounts = list
	return nil
}

func ListImportMedia(ctx context.Context) ([]ImportMediaDevice, error) {
	nodes, err := probeImportMedia(ctx)
	if err != nil {
		return nil, err
	}
	return eligibleImportMedia(nodes), nil
}

func probeImportMedia(ctx context.Context) ([]importMediaBlockDevice, error) {
	result, err := newDiskRunner().Run(ctx, ToolLsblk, "-J", "-b", "-o", importMediaColumns)
	if err != nil {
		return nil, &Error{Code: "import-media-discovery-failed", Operation: "list import media", Err: err}
	}
	var inventory struct {
		BlockDevices []importMediaBlockDevice `json:"blockdevices"`
	}
	if err := json.Unmarshal([]byte(result.Stdout), &inventory); err != nil {
		return nil, &Error{Code: "import-media-discovery-failed", Operation: "decode import media inventory", Err: err}
	}
	if inventory.BlockDevices == nil {
		return nil, &Error{Code: "import-media-discovery-failed", Operation: "decode import media inventory", Err: errors.New("missing block device inventory")}
	}
	return inventory.BlockDevices, nil
}

func resolveImportMediaDevice(ctx context.Context, id string) (ImportMediaDevice, error) {
	devices, err := ListImportMedia(ctx)
	if err != nil {
		return ImportMediaDevice{}, err
	}
	for _, device := range devices {
		if device.ID == id {
			return device, nil
		}
	}
	return ImportMediaDevice{}, &Error{Code: "import-media-device-unavailable", Operation: "resolve import media device"}
}

func eligibleImportMedia(nodes []importMediaBlockDevice) []ImportMediaDevice {
	disks := make(map[string][]importMediaBlockDevice)
	for _, node := range nodes {
		if node.Type == "disk" && importMediaDevNumber.MatchString(node.MajorMinor) {
			disks[node.MajorMinor] = append(disks[node.MajorMinor], node)
		}
	}

	volumes := make(map[string]ImportMediaDevice)
	for _, rows := range disks {
		disk := rows[0]
		diskPath := disk.devicePath()
		if diskPath == "" || slices.ContainsFunc(rows, func(row importMediaBlockDevice) bool {
			return !row.external() || row.systemDisk() || row.devicePath() != diskPath ||
				row.Serial != disk.Serial || row.WWN != disk.WWN || row.TableUUID != disk.TableUUID
		}) {
			continue
		}
		sequence := importMediaDiskSequence(disk.MajorMinor)
		var candidates []importMediaBlockDevice
		for _, row := range rows {
			candidates = append(candidates, row.Children...)
		}
		volumeType := "part"
		if len(candidates) == 0 {
			candidates, volumeType = rows, "disk"
		}
		for _, volume := range candidates {
			if volume.Type != volumeType || !importMediaDevNumber.MatchString(volume.MajorMinor) {
				continue
			}
			candidate := volume.importDevice(disk, sequence)
			if previous, found := volumes[volume.MajorMinor]; found && previous != candidate {
				candidate = ImportMediaDevice{}
			}
			volumes[volume.MajorMinor] = candidate
		}
	}

	devices := make([]ImportMediaDevice, 0, len(volumes))
	for _, device := range volumes {
		if device.ID != "" {
			devices = append(devices, device)
		}
	}
	slices.SortFunc(devices, func(left, right ImportMediaDevice) int {
		return strings.Compare(left.Path, right.Path)
	})
	return devices
}

func (node importMediaBlockDevice) external() bool {
	removable := strings.Trim(strings.ToLower(string(node.Removable)), `"`)
	return removable == "true" || removable == "1" || strings.EqualFold(strings.TrimSpace(node.Transport), "usb")
}

func (node importMediaBlockDevice) systemDisk() bool {
	if strings.EqualFold(strings.TrimSpace(node.Filesystem), "swap") || importMediaSystemMount(node.MountPoint) || slices.ContainsFunc(node.Mounts, importMediaSystemMount) {
		return true
	}
	return slices.ContainsFunc(node.Children, importMediaBlockDevice.systemDisk)
}

func importMediaSystemMount(mount string) bool {
	mount = strings.TrimSpace(mount)
	if strings.EqualFold(mount, "[swap]") {
		return true
	}
	if !strings.HasPrefix(mount, "/") {
		return false
	}
	mount = path.Clean(mount)
	if mount == "/" || mount == "/run" || mount == "/tmp" {
		return true
	}
	for _, systemDir := range []string{
		"/boot", "/efi", "/tci", "/run/live", "/etc", "/usr", "/var", "/home", "/root", "/opt", "/srv", "/lib", "/lib64", "/bin", "/sbin", "/dev", "/proc", "/sys",
	} {
		if mount == systemDir || strings.HasPrefix(mount, systemDir+"/") {
			return true
		}
	}
	return false
}

func (node importMediaBlockDevice) devicePath() string {
	devicePath := node.Path
	if devicePath == "" {
		devicePath = node.Name
		if !strings.HasPrefix(devicePath, "/dev/") {
			devicePath = "/dev/" + devicePath
		}
	}
	if !importMediaDevPath.MatchString(devicePath) {
		return ""
	}
	return devicePath
}

func importMediaDiskSequence(majorMinor string) string {
	data, err := readImportMediaSysfs("/sys/dev/block/" + majorMinor + "/diskseq")
	if err != nil {
		return ""
	}
	sequence, err := strconv.ParseUint(strings.TrimSpace(string(data)), 10, 64)
	if err != nil || sequence == 0 {
		return ""
	}
	return strconv.FormatUint(sequence, 10)
}

func (node importMediaBlockDevice) importDevice(disk importMediaBlockDevice, sequence string) ImportMediaDevice {
	filesystem := strings.ToLower(strings.TrimSpace(node.Filesystem))
	switch filesystem {
	case "vfat", "exfat", "ntfs", "ext2", "ext3", "ext4":
	default:
		return ImportMediaDevice{}
	}
	devicePath := node.devicePath()
	size, err := strconv.ParseUint(string(node.Size), 10, 64)
	if err != nil || size == 0 || len(node.Children) != 0 || devicePath == "" {
		return ImportMediaDevice{}
	}
	label := strings.TrimSpace(node.Label)
	identity, _ := json.Marshal([]string{
		disk.devicePath(), disk.MajorMinor, sequence, disk.Serial, disk.WWN, disk.TableUUID,
		devicePath, node.MajorMinor, strconv.FormatUint(size, 10), filesystem, node.UUID, node.PartUUID, label,
	})
	hash := sha256.Sum256(identity)
	fingerprint := hex.EncodeToString(hash[:])
	if label == "" {
		label = "USB 存储设备 " + fingerprint[:8]
	}
	return ImportMediaDevice{
		ID: "media-" + fingerprint, Label: label, Filesystem: filesystem, SizeBytes: size, Path: devicePath, MajorMinor: node.MajorMinor,
		diskNumber: disk.MajorMinor, diskSeq: sequence,
	}
}
