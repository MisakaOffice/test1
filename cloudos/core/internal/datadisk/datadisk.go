package datadisk

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"clouddesktop/cloudos/core/internal/cachelayout"
	"clouddesktop/cloudos/core/internal/vhdx"
)

const (
	MiB              int64 = 1 << 20
	MinCapacityBytes int64 = 64 * MiB
	MaxCapacityBytes int64 = 1 << 40
)

var (
	ErrNotFound          = errors.New("personal data disk not found")
	ErrCrossOSShare      = errors.New("Windows and Linux instances cannot share a writable personal data disk")
	ErrAlreadyBound      = errors.New("personal data disk or target instance already has an active binding")
	ErrInsufficientSpace = errors.New("insufficient free space after safety reserve for personal data disk")
	hexID                = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

type Disk struct {
	DiskID          string `json:"diskId"`
	Name            string `json:"name"`
	OSType          string `json:"osType"`
	Format          string `json:"format"`
	CapacityBytes   int64  `json:"capacityBytes"`
	BoundInstanceID string `json:"boundInstanceId,omitempty"`
}

type Store struct {
	RegistryDir    string
	LinuxDataDir   string
	WindowsDataDir string
	ReserveBytes   int64
}

func validID(id string) bool {
	return hexID.MatchString(id) && strings.Trim(id, "0") != ""
}

func validName(name string) bool {
	return name != "" && utf8.ValidString(name) && strings.TrimSpace(name) == name && utf8.RuneCountInString(name) <= 64 && strings.IndexFunc(name, unicode.IsControl) < 0
}

func (store Store) dataPath(disk Disk) (string, error) {
	if !validID(disk.DiskID) {
		return "", errors.New("invalid personal data disk ID")
	}
	switch {
	case disk.OSType == "linux" && disk.Format == "ext4":
		if store.LinuxDataDir == "" {
			return "", errors.New("Linux personal data directory is not configured")
		}
		return filepath.Join(store.LinuxDataDir, disk.DiskID+".ext4"), nil
	case disk.OSType == "windows" && disk.Format == "vhdx":
		if store.WindowsDataDir == "" {
			return "", errors.New("Windows personal data directory is not configured")
		}
		return filepath.Join(store.WindowsDataDir, disk.DiskID+".vhdx"), nil
	default:
		return "", errors.New("unsupported personal data disk OS or format")
	}
}

func openDataDir(dir string, create bool) (*os.Root, error) {
	base, parts := filepath.Dir(dir), []string{filepath.Base(dir)}
	if filepath.ToSlash(filepath.Join(filepath.Base(base), filepath.Base(dir))) == cachelayout.UserData {
		parts = []string{filepath.Base(base), filepath.Base(dir)}
		base = filepath.Dir(base)
	}
	parent, err := os.OpenRoot(base)
	if err != nil {
		return nil, err
	}
	for _, part := range parts {
		before, err := parent.Lstat(part)
		if create && errors.Is(err, os.ErrNotExist) {
			if err = parent.Mkdir(part, 0700); err == nil {
				before, err = parent.Lstat(part)
			}
		}
		if err != nil || !before.IsDir() {
			parent.Close()
			return nil, errors.Join(fmt.Errorf("invalid personal disk directory %q", part), err)
		}
		child, err := parent.OpenRoot(part)
		parent.Close()
		if err != nil {
			return nil, err
		}
		after, err := child.Stat(".")
		if err != nil || !os.SameFile(before, after) {
			return nil, errors.Join(errors.New("personal disk directory changed"), err, child.Close())
		}
		parent = child
	}
	return parent, nil
}

func (store Store) checkedBacking(disk Disk) (string, error) {
	path, err := store.dataPath(disk)
	if err != nil {
		return "", err
	}
	dir, err := openDataDir(filepath.Dir(path), false)
	if err != nil {
		return "", err
	}
	defer dir.Close()
	info, err := dir.Lstat(filepath.Base(path))
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 {
		return "", fmt.Errorf("personal data disk backing missing or invalid: %s", disk.DiskID)
	}
	return path, nil
}

func (store Store) ensureRegistry(create bool) (*os.Root, error) {
	if store.RegistryDir == "" {
		return nil, errors.New("personal data disk registry directory is required")
	}
	if create {
		if err := os.MkdirAll(store.RegistryDir, 0700); err != nil {
			return nil, err
		}
	}
	if _, err := os.Lstat(store.RegistryDir); errors.Is(err, os.ErrNotExist) && !create {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	return os.OpenRoot(store.RegistryDir)
}

func readDiskRecord(reg *os.Root, id string) (Disk, error) {
	if !validID(id) {
		return Disk{}, ErrNotFound
	}
	f, err := reg.Open(id + ".json")
	if errors.Is(err, os.ErrNotExist) {
		return Disk{}, ErrNotFound
	} else if err != nil {
		return Disk{}, err
	}
	defer f.Close()
	var d Disk
	dec := json.NewDecoder(io.LimitReader(f, 8192))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&d); err != nil {
		return Disk{}, err
	}
	if dec.Decode(new(any)) != io.EOF {
		return Disk{}, errors.New("trailing personal data disk record")
	}
	if d.DiskID != id || !validName(d.Name) || d.CapacityBytes < MinCapacityBytes || d.CapacityBytes > MaxCapacityBytes || d.CapacityBytes%MiB != 0 {
		return Disk{}, errors.New("corrupt personal data disk record")
	}
	if (d.OSType != "linux" || d.Format != "ext4") && (d.OSType != "windows" || d.Format != "vhdx") {
		return Disk{}, errors.New("invalid personal data disk OS/format pair")
	}
	if d.BoundInstanceID != "" && !validID(d.BoundInstanceID) {
		return Disk{}, errors.New("invalid bound instance ID in personal data disk record")
	}
	return d, nil
}

func writeDiskRecord(reg *os.Root, d Disk) error {
	raw, err := json.Marshal(d)
	if err != nil {
		return err
	}
	tmp := "." + d.DiskID + ".json.tmp"
	_ = reg.Remove(tmp)
	f, err := reg.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(raw)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		_ = reg.Remove(tmp)
		return err
	}
	return reg.Rename(tmp, d.DiskID+".json")
}

func (store Store) Get(id string) (Disk, string, error) {
	reg, err := store.ensureRegistry(false)
	if err != nil {
		return Disk{}, "", err
	}
	if reg == nil {
		return Disk{}, "", ErrNotFound
	}
	defer reg.Close()
	d, err := readDiskRecord(reg, id)
	if err != nil {
		return Disk{}, "", err
	}
	p, err := store.checkedBacking(d)
	if err != nil {
		return Disk{}, "", err
	}
	return d, p, nil
}

func (store Store) List() ([]Disk, error) {
	reg, err := store.ensureRegistry(false)
	if err != nil {
		return nil, err
	}
	if reg == nil {
		return []Disk{}, nil
	}
	defer reg.Close()
	dir, err := reg.Open(".")
	if err != nil {
		return nil, err
	}
	items, err := dir.ReadDir(-1)
	dir.Close()
	if err != nil {
		return nil, err
	}
	out := []Disk{}
	for _, item := range items {
		id, ok := strings.CutSuffix(item.Name(), ".json")
		if !ok || strings.HasPrefix(id, ".") {
			continue
		}
		d, err := readDiskRecord(reg, id)
		if err != nil {
			return nil, err
		}
		if _, err := store.checkedBacking(d); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].DiskID < out[j].DiskID })
	return out, nil
}

func (store Store) Create(ctx context.Context, name, osType string, capacityBytes, availableBytes int64) (Disk, error) {
	if err := ctx.Err(); err != nil {
		return Disk{}, err
	}
	if !validName(name) {
		return Disk{}, errors.New("invalid personal data disk name")
	}
	if osType != "linux" && osType != "windows" {
		return Disk{}, errors.New("OS type must be linux or windows")
	}
	if capacityBytes < MinCapacityBytes || capacityBytes > MaxCapacityBytes || capacityBytes%MiB != 0 {
		return Disk{}, errors.New("personal data disk capacity must be 1 MiB aligned within 64 MiB..1 TiB")
	}
	reserve := max(store.ReserveBytes, 0)
	// Account for all existing registered personal data disks' committed capacity as well.
	existing, err := store.List()
	if err != nil {
		return Disk{}, err
	}
	shared := store.WindowsDataDir != "" && filepath.Clean(store.LinuxDataDir) == filepath.Clean(store.WindowsDataDir)
	var committed int64
	for _, item := range existing {
		if shared || item.OSType == osType {
			committed += item.CapacityBytes
		}
	}
	if availableBytes-reserve-committed < capacityBytes {
		return Disk{}, ErrInsufficientSpace
	}
	var rnd [16]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return Disk{}, err
	}
	id := hex.EncodeToString(rnd[:])
	format := "ext4"
	if osType == "windows" {
		format = "vhdx"
	}
	d := Disk{
		DiskID:        id,
		Name:          name,
		OSType:        osType,
		Format:        format,
		CapacityBytes: capacityBytes,
	}
	backing, err := store.dataPath(d)
	if err != nil {
		return Disk{}, err
	}
	dir, err := openDataDir(filepath.Dir(backing), true)
	if err != nil {
		return Disk{}, err
	}
	defer dir.Close()
	parent, err := dir.Open(".")
	if err != nil {
		return Disk{}, err
	}
	defer parent.Close()
	backing = filepath.Join(dataDirPath(parent), filepath.Base(backing))
	reg, err := store.ensureRegistry(true)
	if err != nil {
		return Disk{}, err
	}
	defer reg.Close()

	if osType == "windows" {
		if err := vhdx.Create(backing, vhdx.CreateOptions{
			VirtualDiskSize:    uint64(capacityBytes),
			BlockSize:          32 * uint32(MiB),
			LogicalSectorSize:  512,
			PhysicalSectorSize: 4096,
		}); err != nil {
			return Disk{}, err
		}
		if err := os.Chmod(backing, 0600); err != nil {
			return Disk{}, errors.Join(err, os.Remove(backing))
		}
	} else {
		if err := createLinuxExt4DataImage(ctx, backing, capacityBytes); err != nil {
			return Disk{}, err
		}
	}
	if err := protectDataImage(parent, backing); err != nil {
		return Disk{}, errors.Join(err, os.Remove(backing))
	}
	if err := writeDiskRecord(reg, d); err != nil {
		_ = os.Remove(backing)
		return Disk{}, err
	}
	return d, nil
}

// Bind explicitly associates a personal data disk with a single compatible OS instance.
// It strictly forbids sharing a writable data disk across Windows and Linux or across two instances simultaneously.
func (store Store) Bind(diskID, instanceID, instanceOSType string, syncInstance func(boundDiskID string) error) (Disk, error) {
	if !validID(diskID) || !validID(instanceID) {
		return Disk{}, errors.New("invalid disk or instance ID")
	}
	if instanceOSType != "linux" && instanceOSType != "windows" {
		return Disk{}, errors.New("invalid instance OS type")
	}
	all, err := store.List()
	if err != nil {
		return Disk{}, err
	}
	var target *Disk
	for i := range all {
		item := &all[i]
		if item.DiskID == diskID {
			target = item
		} else if item.BoundInstanceID == instanceID {
			return Disk{}, ErrAlreadyBound
		}
	}
	if target == nil {
		return Disk{}, ErrNotFound
	}
	if target.OSType != instanceOSType {
		return Disk{}, ErrCrossOSShare
	}
	if target.BoundInstanceID != "" && target.BoundInstanceID != instanceID {
		return Disk{}, ErrAlreadyBound
	}
	if syncInstance != nil {
		if err := syncInstance(diskID); err != nil {
			return Disk{}, err
		}
	}
	reg, err := store.ensureRegistry(true)
	if err != nil {
		return Disk{}, err
	}
	defer reg.Close()
	target.BoundInstanceID = instanceID
	if err := writeDiskRecord(reg, *target); err != nil {
		if syncInstance != nil {
			_ = syncInstance("")
		}
		return Disk{}, err
	}
	return *target, nil
}

func (store Store) Unbind(diskID, instanceID string, syncInstance func(boundDiskID string) error) (Disk, error) {
	if !validID(diskID) || !validID(instanceID) {
		return Disk{}, errors.New("invalid disk or instance ID")
	}
	reg, err := store.ensureRegistry(false)
	if err != nil || reg == nil {
		return Disk{}, ErrNotFound
	}
	defer reg.Close()
	d, err := readDiskRecord(reg, diskID)
	if err != nil {
		return Disk{}, err
	}
	if d.BoundInstanceID != instanceID {
		return Disk{}, errors.New("personal data disk is not bound to this instance")
	}
	if syncInstance != nil {
		if err := syncInstance(""); err != nil {
			return Disk{}, err
		}
	}
	d.BoundInstanceID = ""
	if err := writeDiskRecord(reg, d); err != nil {
		return Disk{}, err
	}
	return d, nil
}

// ReleaseInstanceBindings detaches any personal data disk reference when an instance is deleted,
// strictly preserving the personal data disk file and all user data untouched.
func (store Store) ReleaseInstanceBindings(instanceID string) error {
	if !validID(instanceID) {
		return errors.New("invalid instance ID")
	}
	reg, err := store.ensureRegistry(false)
	if err != nil || reg == nil {
		return err
	}
	defer reg.Close()
	dir, err := reg.Open(".")
	if err != nil {
		return err
	}
	items, err := dir.ReadDir(-1)
	dir.Close()
	if err != nil {
		return err
	}
	for _, item := range items {
		id, ok := strings.CutSuffix(item.Name(), ".json")
		if !ok || strings.HasPrefix(id, ".") {
			continue
		}
		d, err := readDiskRecord(reg, id)
		if err != nil {
			return err
		}
		if d.BoundInstanceID == instanceID {
			d.BoundInstanceID = ""
			if err := writeDiskRecord(reg, d); err != nil {
				return err
			}
		}
	}
	return nil
}
