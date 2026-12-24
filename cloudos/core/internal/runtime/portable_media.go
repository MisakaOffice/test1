package runtime

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
)

const (
	portableImageSuffix = ".cloudos.qcow2"
	portableIndexSuffix = ".cloudos.index"
	portableFATLimit    = 1<<32 - 1
	portablePartLimit   = 2 << 30
	portableMaxParts    = 256
	portableMaxBytes    = int64(portableMaxParts) * portablePartLimit
)

var (
	portableDeviceID = regexp.MustCompile(`^media-[0-9a-f]{64}$`)
	portableFileName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}\.cloudos\.(qcow2|index)$`)
	portableDOSName  = regexp.MustCompile(`(?i)^(CON|PRN|AUX|NUL|COM[0-9]|LPT[0-9])\.`)
)

type PortableFile struct {
	Name      string `json:"name"`
	SizeBytes int64  `json:"sizeBytes"`
}

func ListPortableFiles(ctx context.Context, deviceID string) ([]PortableFile, error) {
	if !portableDeviceID.MatchString(deviceID) {
		return nil, invalidImportMediaArgument("list portable images", "expected a removable device ID")
	}
	var files []PortableFile
	err := withPortableReadVolume(ctx, deviceID, func(volume importMediaVolume) error {
		var err error
		files, err = listPortableVolume(ctx, volume)
		return err
	})
	return files, err
}

func WithPortableInput(ctx context.Context, deviceID, name string, callback func(io.ReaderAt, int64) error) error {
	return withPortableInput(ctx, deviceID, name, callback, usePortableInput)
}

func WithPortablePreviewInput(ctx context.Context, deviceID, name string, callback func(io.ReaderAt, int64) error) error {
	return withPortableInput(ctx, deviceID, name, callback, usePortablePreviewInput)
}

func withPortableInput(ctx context.Context, deviceID, name string, callback func(io.ReaderAt, int64) error, use func(context.Context, importMediaVolume, string, func(io.ReaderAt, int64) error) error) error {
	if !portableDeviceID.MatchString(deviceID) || !validPortableFileName(name) || callback == nil {
		return invalidImportMediaArgument("read portable image", "expected a device ID, a portable file name and a reader callback")
	}
	return withPortableReadVolume(ctx, deviceID, func(volume importMediaVolume) error {
		return use(ctx, volume, name, callback)
	})
}

func WithPortableOutput(ctx context.Context, deviceID, name string, maxBytes int64, callback func(destination string) error) error {
	if !portableDeviceID.MatchString(deviceID) || !validPortableFileName(name) || !strings.HasSuffix(name, portableImageSuffix) ||
		maxBytes <= 0 || maxBytes > portableMaxBytes || callback == nil {
		return invalidImportMediaArgument("write portable image", "expected a device ID, a .cloudos.qcow2 name, a positive size bound and a writer callback")
	}
	return portableMediaError("portable-media-write-failed", "write portable image", name, withPortableWriteVolume(ctx, deviceID, name, maxBytes, callback))
}

func validPortableFileName(name string) bool {
	return portableFileName.MatchString(name) && !portableDOSName.MatchString(name)
}

func supportedPortableFilesystem(filesystem string) bool {
	switch filesystem {
	case "ext4", "ntfs", "exfat", "vfat":
		return true
	default:
		return false
	}
}

func listPortableVolume(ctx context.Context, volume importMediaVolume) ([]PortableFile, error) {
	directory, err := volume.openDirectory("")
	if err != nil {
		return nil, err
	}
	defer directory.Close()
	files := make([]PortableFile, 0)
	for scanned := 0; scanned < importMediaMaxScanned && len(files) < importMediaMaxEntries; {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		names, err := directory.Readdirnames(min(64, importMediaMaxScanned-scanned))
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		if len(names) == 0 {
			break
		}
		scanned += len(names)
		for _, name := range names {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if !validPortableFileName(name) {
				continue
			}
			info, err := volume.inspectChild(directory, name)
			if errors.Is(err, os.ErrNotExist) || errors.Is(err, errImportMediaUnsafePath) {
				continue
			}
			if err != nil {
				return nil, err
			}
			if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > portableMaxBytes {
				continue
			}
			size := info.Size()
			if strings.HasSuffix(name, portableIndexSuffix) {
				index, err := readPortableIndex(volume, name)
				if errors.Is(err, errPortableInvalidIndex) || errors.Is(err, os.ErrNotExist) || errors.Is(err, errImportMediaUnsafePath) {
					continue
				}
				if err != nil {
					return nil, err
				}
				size = index.SizeBytes
			}
			files = append(files, PortableFile{Name: name, SizeBytes: size})
			if len(files) == importMediaMaxEntries {
				break
			}
		}
	}
	slices.SortFunc(files, func(left, right PortableFile) int { return strings.Compare(left.Name, right.Name) })
	return files, ctx.Err()
}

func portableMediaError(code, operation, name string, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		code = "portable-media-canceled"
	} else {
		var existing *Error
		if errors.As(err, &existing) {
			return err
		}
		if errors.Is(err, os.ErrExist) {
			code = "portable-media-file-exists"
		} else if isPortableDiskFull(err) {
			code = "insufficient-space"
		}
	}
	return &Error{Code: code, Operation: operation, Path: name, Err: err}
}

func portableVolumeUnavailable(err error) error {
	return &Error{Code: "import-media-device-unavailable", Operation: "revalidate portable media", Err: fmt.Errorf("selected volume is unavailable or changed: %w", err)}
}
