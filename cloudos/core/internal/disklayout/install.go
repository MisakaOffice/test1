package disklayout

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
)

var nativeMounts = Mounts{ESP: "/boot/efi", Cloud: "/", Cache: "/mnt/cloudos-wincache"}

type InstallRequest struct {
	TargetDisk     string
	SourceRoot     string
	CloudGiB       uint64
	ReserveTailGiB uint64
	Apply          bool
	Confirmation   string
	EraseExisting  bool
	RegisterUEFI   bool
}

type InstallPartition struct {
	Device      string `json:"device"`
	PartUUID    string `json:"partuuid"`
	Filesystem  string `json:"filesystem"`
	OffsetBytes uint64 `json:"offsetBytes"`
	SizeBytes   uint64 `json:"sizeBytes"`
}

type InstallPreview struct {
	TargetDisk         string             `json:"targetDisk"`
	SourceRoot         string             `json:"sourceRoot"`
	LogicalSectorBytes uint64             `json:"logicalSectorBytes"`
	KernelVersion      string             `json:"kernelVersion"`
	CloudLoader        string             `json:"cloudLoader"`
	Plan               Plan               `json:"plan"`
	Confirmation       string             `json:"confirmation"`
	EraseExisting      bool               `json:"eraseExisting"`
	PartitionTable     string             `json:"partitionTable"`
	ExistingPartitions []InstallPartition `json:"existingPartitions"`
	UEFIReady          bool               `json:"uefiReady"`
}

type InstallResult struct {
	Identity          Identity `json:"identity"`
	Layout            string   `json:"layout"`
	CloudLoader       string   `json:"cloudLoader"`
	BootRegistration  string   `json:"bootRegistration"`
	CloudBoot         string   `json:"cloudBoot,omitempty"`
	FirstBootVerified bool     `json:"firstBootVerified"`
}

type installTarget struct {
	InstallPreview
	number, sourceDisks  string
	diskSeq              string
	sourceMountID        uint64
	bootFingerprint      string
	bootID               string
	partitionFingerprint string
	firmwareFingerprint  string
	firmwareSlot         uint16
}

func runInstall(ctx context.Context, request InstallRequest, uid int, inspect func(context.Context, InstallRequest) (installTarget, error), apply func(context.Context, installTarget) (Identity, error)) (Identity, error) {
	if uid != 0 {
		return Identity{}, errors.New("CloudOS installation requires root")
	}
	if !request.Apply || request.Confirmation == "" {
		return Identity{}, errors.New("installation requires explicit apply and the confirmation from a separate preflight")
	}
	if err := validateInstallPaths(request); err != nil {
		return Identity{}, err
	}
	if err := ctx.Err(); err != nil {
		return Identity{}, err
	}
	target, err := inspect(ctx, request)
	if err != nil {
		return Identity{}, err
	}
	if request.Confirmation != target.Confirmation || request.EraseExisting != target.EraseExisting || request.RegisterUEFI != target.UEFIReady {
		return Identity{}, errors.New("installation confirmation does not match the current target and source")
	}
	return apply(ctx, target)
}

func validateInstallPaths(request InstallRequest) error {
	if !cleanAbsolutePath(request.TargetDisk) || !strings.HasPrefix(request.TargetDisk, "/dev/") ||
		!cleanAbsolutePath(request.SourceRoot) || request.SourceRoot == "/" {
		return errors.New("specify an absolute block device under /dev and a separate absolute source root mount")
	}
	return nil
}

func (target *installTarget) setConfirmation() {
	payload, _ := json.Marshal([]any{target.TargetDisk, target.SourceRoot, target.LogicalSectorBytes, target.Plan, target.number, target.sourceDisks, target.diskSeq, target.sourceMountID, target.bootFingerprint,
		target.bootID, target.EraseExisting, target.partitionFingerprint, target.ExistingPartitions, target.UEFIReady, target.firmwareFingerprint, target.firmwareSlot})
	digest := sha256.Sum256(payload)
	target.Confirmation = fmt.Sprintf("INSTALL-%x", digest[:])
}

func verifyEmptyCandidate(device blockDevice, mounts []mountEntry, sourceDisks string) error {
	if err := verifyInstallCandidate(device, mounts, sourceDisks); err != nil {
		return err
	}
	if device.TableType != "" || device.TableGUID != "" || device.PartGUID != "" || device.Filesystem != "" || len(device.Children) != 0 {
		return errors.New("target has a partition table, filesystem or stacked devices; existing layouts are never overwritten")
	}
	return nil
}

func verifyInstallCandidate(device blockDevice, mounts []mountEntry, sourceDisks string) error {
	if !device.localWritableDisk() || sourceDisks == "" || strings.Contains(","+sourceDisks+",", ","+device.Number+",") {
		return errors.New("target is not a local writable, nonremovable disk distinct from the source disk")
	}
	for _, mount := range mounts {
		if mount.Number == device.Number {
			return errors.New("target is mounted or in use")
		}
		for _, part := range device.Children {
			if mount.Number == part.Number {
				return errors.New("a target partition is mounted or in use")
			}
		}
	}
	return nil
}

func verifyEraseCandidate(device blockDevice, mounts []mountEntry, sourceDisks string) error {
	if err := verifyInstallCandidate(device, mounts, sourceDisks); err != nil {
		return err
	}
	if device.TableType != "gpt" || !validGUID(device.TableGUID) || device.PartGUID != "" || device.Filesystem != "" || len(device.Children) == 0 {
		return errors.New("erasure requires an existing, recognized GPT with direct partitions")
	}
	numbers := map[string]bool{device.Number: true}
	guids := map[string]bool{strings.ToLower(device.TableGUID): true}
	for _, part := range device.Children {
		guid := strings.ToLower(part.PartGUID)
		if part.Type != "part" || !deviceName(part.Name) || !deviceNumberPattern.MatchString(part.Number) || numbers[part.Number] || !validGUID(guid) || guids[guid] ||
			!explicitlyFalse(part.ReadOnly) || len(part.Children) != 0 || !part.reportsParentGPT(device) ||
			part.SizeBytes == 0 || part.SizeBytes > device.SizeBytes || part.Start512 == 0 || part.Start512 > (device.SizeBytes-part.SizeBytes)/512 {
			return errors.New("cannot verify a direct, unstacked target partition")
		}
		numbers[part.Number], guids[guid] = true, true
	}
	return nil
}

func deviceName(name string) bool {
	return name != "" && name != "." && name != ".." && strings.Trim(name, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_.") == ""
}

func requireZeroDisk(ctx context.Context, file io.ReaderAt, size int64) error {
	if size <= 0 {
		return errors.New("cannot verify an empty disk with unknown capacity")
	}
	const chunk = 4 << 20
	data, zeros := make([]byte, chunk), make([]byte, chunk)
	for offset := int64(0); offset < size; {
		if err := ctx.Err(); err != nil {
			return err
		}
		window := data[:min(size-offset, chunk)]
		if _, err := file.ReadAt(window, offset); err != nil {
			return fmt.Errorf("check empty disk at byte %d: %w", offset, err)
		}
		if !bytes.Equal(window, zeros[:len(window)]) {
			return fmt.Errorf("target contains nonzero data in the range beginning at byte %d; refusing to overwrite it", offset)
		}
		offset += int64(len(window))
	}
	return ctx.Err()
}

var installBootNumber = regexp.MustCompile(`^[0-9A-F]{4}$`)

func writeInstalledConfig(root *os.Root, identity Identity, cloudBoot, cmdline string) error {
	if !validRegistration(nativeMounts, identity) {
		return errors.New("cannot persist an invalid disk registration")
	}
	if cloudBoot != "" && !installBootNumber.MatchString(cloudBoot) {
		return errors.New("invalid CloudOS boot option number")
	}
	if _, err := root.Lstat(registrationRelative); !errors.Is(err, os.ErrNotExist) {
		return errors.New("refusing to replace an existing native VHDX registration")
	}
	if err := root.MkdirAll("etc/tci", 0755); err != nil {
		return err
	}
	if err := root.MkdirAll(registryRelative, 0700); err != nil {
		return err
	}
	registry, err := root.Open(registryRelative)
	if err != nil {
		return err
	}
	if os.Geteuid() == 0 {
		err = errors.Join(registry.Chown(0, 0), registry.Chmod(0700))
	}
	if err := errors.Join(err, registry.Close()); err != nil {
		return err
	}
	fstab := fmt.Sprintf("PARTUUID=%s / ext4 defaults 0 1\nPARTUUID=%s /boot/efi vfat rw,umask=0077 0 2\nPARTUUID=%s /mnt/cloudos-wincache ntfs-3g rw,nosuid,nodev,uid=0,gid=0,umask=0077,norecover,nofail,x-systemd.device-timeout=15s 0 0\n",
		identity.CloudPARTUUID, identity.ESPPARTUUID, identity.CachePARTUUID)
	if err := writeInstallFile(root, "etc/fstab", []byte(fstab), 0644); err != nil {
		return err
	}
	if err := configureLocalHostname(root); err != nil {
		return fmt.Errorf("configure local hostname resolution: %w", err)
	}
	config := struct {
		Protocol    int      `json:"protocol"`
		Identity    Identity `json:"identity"`
		CloudBoot   string   `json:"cloud_boot"`
		WindowsBoot string   `json:"windows_boot"`
	}{Protocol: 1, Identity: identity, CloudBoot: cloudBoot}
	data, err := json.Marshal(config)
	if err != nil {
		return err
	}
	if err := writeInstallFile(root, registrationRelative, append(data, '\n'), 0600); err != nil {
		return err
	}
	return writeFleetConfig(root, cmdline)
}

func configureLocalHostname(root *os.Root) error {
	read := func(path string) (string, error) {
		info, err := root.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
			return "", fmt.Errorf("invalid installation file %s", path)
		}
		data, err := root.ReadFile(path)
		return string(data), err
	}
	replace := func(path, content string) error {
		if err := writeInstallFile(root, path+".cloudos-new", []byte(content), 0644); err != nil {
			return err
		}
		return root.Rename(path+".cloudos-new", path)
	}
	hostname, err := read("etc/hostname")
	if err != nil {
		return err
	}
	hosts, err := read("etc/hosts")
	if err != nil {
		return err
	}
	hostname = strings.TrimSpace(hostname)
	if hostname == "" {
		hostname = "cloudos"
		if err := replace("etc/hostname", hostname+"\n"); err != nil {
			return err
		}
	}
	if !regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]{0,63}$`).MatchString(hostname) {
		return errors.New("invalid installed hostname")
	}
	known := make(map[string]bool)
	for line := range strings.SplitSeq(hosts, "\n") {
		entry, _, _ := strings.Cut(line, "#")
		fields := strings.Fields(entry)
		if len(fields) < 2 {
			continue
		}
		for _, alias := range fields[1:] {
			known[strings.ToLower(alias)] = true
		}
	}
	var additions string
	if !known["localhost"] {
		additions = "127.0.0.1 localhost\n"
	}
	if !known[strings.ToLower(hostname)] && !strings.EqualFold(hostname, "localhost") {
		additions += "127.0.1.1 " + hostname + "\n"
	}
	if additions == "" {
		return nil
	}
	if hosts != "" && !strings.HasSuffix(hosts, "\n") {
		hosts += "\n"
	}
	return replace("etc/hosts", hosts+additions)
}

func writeInstallFile(root *os.Root, name string, data []byte, mode os.FileMode) error {
	file, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	if os.Geteuid() == 0 {
		err = file.Chown(0, 0)
	}
	if err == nil {
		err = file.Chmod(mode)
	}
	if err == nil {
		_, err = file.Write(data)
	}
	if err == nil {
		err = file.Sync()
	}
	return errors.Join(err, file.Close())
}
