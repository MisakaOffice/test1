package disklayout

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"path"
	"strings"
)

type ExpandRequest struct {
	TargetDisk string
	TargetRoot string
	AddGiB     uint64
	UseAll     bool
}

type ExpandPreview struct {
	TargetDisk               string   `json:"targetDisk"`
	TargetRoot               string   `json:"targetRoot"`
	Identity                 Identity `json:"identity"`
	DiskSequence             string   `json:"diskSequence"`
	VolumeSerial             string   `json:"volumeSerial"`
	DiskBytes                uint64   `json:"diskBytes"`
	LogicalSectorBytes       uint64   `json:"logicalSectorBytes"`
	StartLBA                 uint64   `json:"startLba"`
	CurrentEndLBA            uint64   `json:"currentEndLba"`
	ProposedEndLBA           uint64   `json:"proposedEndLba"`
	CurrentPartitionBytes    uint64   `json:"currentPartitionBytes"`
	CurrentVolumeBytes       uint64   `json:"currentVolumeBytes"`
	ProposedPartitionBytes   uint64   `json:"proposedPartitionBytes"`
	ExpandableBytes          uint64   `json:"expandableBytes"`
	VolumeFreeBytes          *uint64  `json:"volumeFreeBytes"`
	LayoutSystemReserveBytes uint64   `json:"layoutSystemReserveBytes"`
	BackupGPTAtOldEnd        bool     `json:"backupGptAtOldEnd"`
	ApplySupported           bool     `json:"applySupported"`
	ApplyBlockedReason       string   `json:"applyBlockedReason"`
}

func validateExpandRequest(request ExpandRequest) error {
	if !cleanAbsolutePath(request.TargetDisk) || path.Dir(request.TargetDisk) != "/dev" ||
		!cleanAbsolutePath(request.TargetRoot) || request.TargetRoot == "/" {
		return errors.New("specify a canonical whole disk directly under /dev and a separate absolute offline CloudOS root mount")
	}
	if request.UseAll == (request.AddGiB != 0) || request.AddGiB > math.MaxUint64/gib {
		return errors.New("specify exactly one of --use-all or a positive --add-gib in range")
	}
	return nil
}

func planExpansion(layout expansionGPT, request ExpandRequest) (ExpandPreview, error) {
	if request.UseAll == (request.AddGiB != 0) || request.AddGiB > math.MaxUint64/gib {
		return ExpandPreview{}, errors.New("invalid expansion amount")
	}
	cache := layout.partitions[3]
	sector := layout.sector
	available := (layout.lastUsable - cache.end) * sector
	add := request.AddGiB * gib
	if request.UseAll {
		add = available
	}
	if add > available {
		return ExpandPreview{}, fmt.Errorf("requested %d bytes but only %d adjacent bytes are available", add, available)
	}
	current := (cache.end - cache.start + 1) * sector
	return ExpandPreview{
		TargetDisk: request.TargetDisk, TargetRoot: request.TargetRoot,
		DiskBytes: layout.capacity, LogicalSectorBytes: sector, StartLBA: cache.start,
		CurrentEndLBA: cache.end, ProposedEndLBA: cache.end + add/sector,
		CurrentPartitionBytes: current, ProposedPartitionBytes: current + add,
		ExpandableBytes: available, LayoutSystemReserveBytes: cacheSystemReserve,
		BackupGPTAtOldEnd:  layout.oldBackup,
		ApplyBlockedReason: "no verified offline writer, NTFS readiness check or transaction recovery",
	}, nil
}

func matchExpansionGeometry(disk blockDevice, layout expansionGPT) error {
	if disk.SectorBytes != layout.sector || disk.SizeBytes != layout.capacity || len(disk.Children) != len(layout.partitions) {
		return errors.New("kernel disk geometry does not match the inspected GPT")
	}
	for index, part := range layout.partitions {
		kernel := disk.Children[index]
		if kernel.Start512 != part.start*layout.sector/512 || kernel.SizeBytes != (part.end-part.start+1)*layout.sector {
			return fmt.Errorf("kernel boundaries for P%d do not match GPT", index+1)
		}
	}
	return nil
}

func readExpansionNTFS(reader io.ReaderAt, sector, partitionBytes uint64) (string, uint64, error) {
	if !validSectorSize(sector) || partitionBytes < 2*sector || partitionBytes > math.MaxInt64 || partitionBytes%sector != 0 {
		return "", 0, errors.New("invalid NTFS partition geometry")
	}
	boot, err := expansionRead(reader, 0, sector)
	if err != nil {
		return "", 0, fmt.Errorf("read NTFS boot sector: %w", err)
	}
	last, serial, ok := expansionNTFSBoot(boot, sector)
	if !ok || last == 0 || last >= partitionBytes/sector {
		return "", 0, errors.New("unsupported NTFS boot sector or volume outside WINCACHE")
	}
	backup, err := expansionRead(reader, partitionBytes-sector, sector)
	if err != nil {
		return "", 0, fmt.Errorf("read NTFS backup boot sector: %w", err)
	}
	if !matchingExpansionNTFSBoot(boot, backup, sector) && last*sector != partitionBytes-sector {
		backup, err = expansionRead(reader, last*sector, sector)
		if err != nil {
			return "", 0, fmt.Errorf("read NTFS backup at the declared volume end: %w", err)
		}
	}
	if !matchingExpansionNTFSBoot(boot, backup, sector) {
		return "", 0, errors.New("NTFS boot records disagree")
	}
	return fmt.Sprintf("%016x", serial), (last + 1) * sector, nil
}

func matchingExpansionNTFSBoot(boot, backup []byte, sector uint64) bool {
	_, _, valid := expansionNTFSBoot(backup, sector)
	return valid && string(boot[3:84]) == string(backup[3:84])
}

func expansionNTFSBoot(boot []byte, sector uint64) (last, serial uint64, valid bool) {
	last = binary.LittleEndian.Uint64(boot[40:])
	serial = binary.LittleEndian.Uint64(boot[72:])
	return last, serial, serial != 0 && string(boot[3:11]) == "NTFS    " &&
		uint64(binary.LittleEndian.Uint16(boot[11:])) == sector && boot[510] == 0x55 && boot[511] == 0xaa
}

func checkExpansionMounts(mounts []mountEntry, disk blockDevice, target string, sourceDevice func(string) (string, error)) (mountEntry, error) {
	var root mountEntry
	if len(disk.Children) != 4 {
		return root, errors.New("missing disk partition inventory")
	}
	for _, mount := range mounts {
		if mount.Target == target {
			if root.ID != 0 || mount.ID == 0 || mount.Number != disk.Children[2].Number || mount.Root != "/" ||
				mount.Filesystem != "ext4" || !readOnlyExpansionMount(mount.VFSOptions) || !readOnlyExpansionMount(mount.FSOptions) {
				return mountEntry{}, errors.New("target root must be a unique full read-only ext4 mount of P3")
			}
			root = mount
			continue
		}
		if strings.HasPrefix(mount.Target, target+"/") {
			return mountEntry{}, errors.New("nested mount under the offline CloudOS root")
		}
		number := mount.Number
		if mount.Filesystem == "fuseblk" {
			var err error
			number, err = sourceDevice(mount.Source)
			if err != nil {
				return mountEntry{}, fmt.Errorf("cannot verify userspace block mount %q: %w", mount.Target, err)
			}
		}
		if number == disk.Number {
			return mountEntry{}, fmt.Errorf("whole disk mounted at %q", mount.Target)
		}
		for _, part := range disk.Children {
			if number == part.Number {
				return mountEntry{}, fmt.Errorf("another target disk mount at %q", mount.Target)
			}
		}
	}
	if root.ID == 0 {
		return mountEntry{}, errors.New("offline CloudOS root is not mounted")
	}
	return root, nil
}

func readOnlyExpansionMount(options string) bool {
	readOnly := false
	for option := range strings.SplitSeq(options, ",") {
		switch option {
		case "ro":
			readOnly = true
		case "rw":
			return false
		}
	}
	return readOnly
}
