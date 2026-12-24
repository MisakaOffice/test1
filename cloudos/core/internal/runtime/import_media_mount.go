package runtime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type importMediaVolume interface {
	openDirectory(string) (*os.File, error)
	inspectChild(*os.File, string) (os.FileInfo, error)
	openImage(string) (*os.File, error)
	Close() error
}

type importMediaMountSpec struct {
	filesystem string
	data       string
}

func importMediaSpec(filesystem string) (importMediaMountSpec, error) {
	spec := importMediaMountSpec{filesystem: filesystem}
	switch filesystem {
	case "vfat":
		spec.data = "utf8"
	case "exfat":
		spec.data = "iocharset=utf8"
	case "ext2":
	case "ext3", "ext4":
		spec.data = "noload"
	case "ntfs":
		spec.data = "norecover"
	default:
		return importMediaMountSpec{}, &Error{Code: "import-media-unsupported-filesystem", Operation: "mount import media", Err: fmt.Errorf("unsupported filesystem %q", filesystem)}
	}
	return spec, nil
}

func (spec importMediaMountSpec) ntfsArguments(source, target string) []string {
	return []string{"-o", "ro,nosuid,nodev,noexec," + spec.data, source, target}
}

type importMediaMountOps struct {
	resolve       func(context.Context, string) (ImportMediaDevice, error)
	pin           func(ImportMediaDevice) (*os.File, error)
	checkExisting func(ImportMediaDevice) error
	attach        func(context.Context, importMediaMountSpec, *os.File, string) error
	openVolume    func(importMediaMountSpec, ImportMediaDevice, *os.File, string) (importMediaVolume, error)
	detach        func(string) error
}

func runImportMediaMount(ctx context.Context, id, tempBase string, ops importMediaMountOps, use func(importMediaVolume) error) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	device, err := ops.resolve(ctx, id)
	if err != nil {
		return err
	}
	spec, err := importMediaSpec(device.Filesystem)
	if err != nil {
		return err
	}
	source, err := ops.pin(device)
	if err != nil {
		return &Error{Code: "import-media-device-unavailable", Operation: "open import media device", Err: err}
	}
	defer source.Close()
	if err := ops.checkExisting(device); err != nil {
		return err
	}
	privateDir, err := os.MkdirTemp(tempBase, "cloudos-import-media-")
	if err != nil {
		return &Error{Code: "import-media-mount-failed", Operation: "create private import media directory", Err: err}
	}
	mountpoint := filepath.Join(privateDir, "volume")
	attempted := false
	defer func() {
		if attempted {
			if detachErr := ops.detach(mountpoint); detachErr != nil {
				err = errors.Join(err, &Error{Code: "import-media-unmount-failed", Operation: "unmount import media", Err: detachErr})
				return
			}
		}
		for _, name := range []string{mountpoint, privateDir} {
			if removeErr := os.Remove(name); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
				err = errors.Join(err, &Error{Code: "import-media-cleanup-failed", Operation: "remove private import media directory", Err: removeErr})
			}
		}
	}()
	if err := os.Mkdir(mountpoint, 0700); err != nil {
		return &Error{Code: "import-media-mount-failed", Operation: "create import media mountpoint", Err: err}
	}
	if err := revalidateImportMediaDevice(ctx, ops, id, device); err != nil {
		return err
	}
	attempted = true
	mountErr := ops.attach(ctx, spec, source, mountpoint)
	if err := ctx.Err(); err != nil {
		return err
	}
	if mountErr != nil {
		return &Error{Code: "import-media-mount-failed", Operation: "mount import media read-only", Err: mountErr}
	}
	volume, err := ops.openVolume(spec, device, source, mountpoint)
	if err != nil {
		return &Error{Code: "import-media-mount-unverified", Operation: "verify private import media mount", Err: err}
	}
	defer volume.Close()
	if err := revalidateImportMediaDevice(ctx, ops, id, device); err != nil {
		return err
	}
	if err := use(volume); err != nil {
		return err
	}
	return ctx.Err()
}

func revalidateImportMediaDevice(ctx context.Context, ops importMediaMountOps, id string, device ImportMediaDevice) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	current, err := ops.resolve(ctx, id)
	if err != nil {
		return err
	}
	if current.Path != device.Path || current.MajorMinor != device.MajorMinor || current.Filesystem != device.Filesystem {
		return &Error{Code: "import-media-device-unavailable", Operation: "revalidate import media device", Err: errors.New("selected device changed")}
	}
	return ctx.Err()
}

type importMediaMountInfo struct {
	id           string
	majorMinor   string
	root         string
	target       string
	mountOptions string
	filesystem   string
	source       string
	superOptions string
}

var importMediaMountEscapes = strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)

func parseImportMediaMountInfo(line string) (importMediaMountInfo, error) {
	fields := strings.Split(line, " ")
	if len(fields) < 10 {
		return importMediaMountInfo{}, errors.New("malformed mountinfo record")
	}
	separator := slices.Index(fields[6:], "-")
	if separator < 0 || separator+6 != len(fields)-4 {
		return importMediaMountInfo{}, errors.New("malformed mountinfo separator")
	}
	return importMediaMountInfo{
		id: fields[0], majorMinor: fields[2], root: importMediaMountEscapes.Replace(fields[3]),
		target: importMediaMountEscapes.Replace(fields[4]), mountOptions: fields[5],
		filesystem: fields[len(fields)-3], source: importMediaMountEscapes.Replace(fields[len(fields)-2]), superOptions: fields[len(fields)-1],
	}, nil
}

func (mount importMediaMountInfo) readOnly() bool {
	return hasImportMediaMountOption(mount.mountOptions, "ro") && hasImportMediaMountOption(mount.superOptions, "ro")
}

func hasImportMediaMountOption(options, option string) bool {
	for configured := range strings.SplitSeq(options, ",") {
		if configured == option {
			return true
		}
	}
	return false
}

func matchesImportMediaMount(mount importMediaMountInfo, spec importMediaMountSpec, device ImportMediaDevice, mountID, source, target string) bool {
	if mount.id != mountID || mount.target != target || mount.root != "/" || (mount.source != source && mount.source != device.Path) || !mount.readOnly() {
		return false
	}
	for _, option := range []string{"nosuid", "nodev", "noexec"} {
		if !hasImportMediaMountOption(mount.mountOptions, option) {
			return false
		}
	}
	if spec.filesystem == "ntfs" {
		return mount.filesystem == "fuseblk"
	}
	return mount.filesystem == spec.filesystem && mount.majorMinor == device.MajorMinor
}
