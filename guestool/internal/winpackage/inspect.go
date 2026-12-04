package winpackage

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
)

type Status string

const (
	StatusMissing              Status = "missing"
	StatusInvalid              Status = "invalid"
	StatusSignatureUnavailable Status = "signature_unavailable"
	StatusSignatureRejected    Status = "signature_rejected"
	StatusSignatureVerified    Status = "signature_verified"
	StatusInspectionError      Status = "inspection_error"
)

type FileReport struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
}

type Report struct {
	Status            Status       `json:"status"`
	StructureValid    bool         `json:"structure_valid"`
	SignatureVerified bool         `json:"signature_verified"`
	Files             []FileReport `json:"files"`
	Reason            string       `json:"reason,omitempty"`
}

const (
	serviceName = "CloudOSLayerDisk"
	infName     = serviceName + ".inf"
	sysName     = serviceName + ".sys"
	catName     = serviceName + ".cat"
	hardwareID  = `ACPI\CLOS0001`
)

var packageEntries = [...]struct {
	name string
	max  int64
}{
	{infName, 1 << 20},
	{sysName, 64 << 20},
	{catName, 16 << 20},
}

type packageFiles [len(packageEntries)][]byte

var (
	errInvalidPackage       = errors.New("invalid driver package")
	errSignatureUnavailable = errors.New("Windows kernel-policy verification unavailable")
	errSignatureRejected    = errors.New("Windows kernel-policy verification rejected")
)

func Inspect(ctx context.Context, root string) (Report, error) {
	return inspect(ctx, root, verifySignature)
}

func inspect(ctx context.Context, root string, verify func(context.Context, packageFiles) error) (Report, error) {
	report := Report{Files: make([]FileReport, 0, len(packageEntries))}
	if err := ctx.Err(); err != nil {
		return inspectionError(report, err)
	}
	if root == "" {
		return blocked(report, StatusMissing, "no package directory supplied")
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return inspectionError(report, err)
	}
	files, manifest, err := readPackage(ctx, root)
	if manifest != nil {
		report.Files = manifest
	}
	if err != nil {
		switch {
		case errors.Is(err, os.ErrNotExist):
			return blocked(report, StatusMissing, err.Error())
		case errors.Is(err, errInvalidPackage):
			return blocked(report, StatusInvalid, err.Error())
		default:
			return inspectionError(report, err)
		}
	}
	if err := validateINF(files[0]); err != nil {
		return blocked(report, StatusInvalid, infName+": "+err.Error())
	}
	if err := validateDriver(files[1]); err != nil {
		return blocked(report, StatusInvalid, sysName+": "+err.Error())
	}
	report.StructureValid = true
	if err := ctx.Err(); err != nil {
		return inspectionError(report, err)
	}
	err = verify(ctx, files)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return inspectionError(report, ctxErr)
	}
	switch {
	case errors.Is(err, errSignatureUnavailable):
		return blocked(report, StatusSignatureUnavailable, err.Error())
	case errors.Is(err, errSignatureRejected):
		return blocked(report, StatusSignatureRejected, err.Error())
	case err != nil:
		return inspectionError(report, err)
	}
	_, currentManifest, err := readPackage(ctx, root)
	if err != nil && !errors.Is(err, errInvalidPackage) && !errors.Is(err, os.ErrNotExist) {
		return inspectionError(report, err)
	}
	if err != nil || !slices.Equal(manifest, currentManifest) {
		report.StructureValid = false
		return blocked(report, StatusInvalid, "package changed during signature verification")
	}
	report.Status = StatusSignatureVerified
	report.SignatureVerified = true
	return report, nil
}

func blocked(report Report, status Status, reason string) (Report, error) {
	report.Status = status
	report.Reason = reason
	return report, nil
}

func inspectionError(report Report, err error) (Report, error) {
	report.Status = StatusInspectionError
	report.Reason = err.Error()
	return report, err
}

func readPackage(ctx context.Context, path string) (packageFiles, []FileReport, error) {
	var files packageFiles
	if err := ctx.Err(); err != nil {
		return files, nil, err
	}
	before, err := os.Lstat(path)
	if err != nil {
		return files, nil, fmt.Errorf("inspect package directory: %w", err)
	}
	if !before.IsDir() || isLink(before) {
		return files, nil, fmt.Errorf("%w: package root must be a directory without links", errInvalidPackage)
	}
	if err := checkPackageParents(path); err != nil {
		return files, nil, err
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return files, nil, fmt.Errorf("open package directory: %w", err)
	}
	defer root.Close()
	directory, err := root.Open(".")
	if err != nil {
		return files, nil, err
	}
	defer directory.Close()
	opened, err := directory.Stat()
	if err != nil {
		return files, nil, err
	}
	if !os.SameFile(before, opened) || isLink(opened) {
		return files, nil, fmt.Errorf("%w: package directory changed while opening", errInvalidPackage)
	}

	manifest := make([]FileReport, 0, len(files))
	var invalid, missing error
	for index, item := range packageEntries {
		data, err := readPackageFile(ctx, root, item.name, item.max)
		switch {
		case errors.Is(err, os.ErrNotExist):
			if missing == nil {
				missing = fmt.Errorf("%s: %w", item.name, err)
			}
		case errors.Is(err, errInvalidPackage):
			if invalid == nil {
				invalid = fmt.Errorf("%s: %w", item.name, err)
			}
		case err != nil:
			return files, manifest, fmt.Errorf("%s: %w", item.name, err)
		default:
			files[index] = data
			manifest = append(manifest, FileReport{Name: item.name, SHA256: fmt.Sprintf("%x", sha256.Sum256(data))})
		}
	}
	names, err := directory.Readdirnames(len(files) + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return files, manifest, err
	}
	for _, name := range names {
		if name != infName && name != sysName && name != catName {
			return files, manifest, fmt.Errorf("%w: expected only %s, %s and %s", errInvalidPackage, infName, sysName, catName)
		}
	}
	current, err := os.Lstat(path)
	if err != nil {
		return files, manifest, err
	}
	if !os.SameFile(opened, current) || isLink(current) {
		return files, manifest, fmt.Errorf("%w: package directory changed during inspection", errInvalidPackage)
	}
	if err := ctx.Err(); err != nil {
		return files, manifest, err
	}
	if invalid != nil {
		return files, manifest, invalid
	}
	if missing != nil {
		return files, manifest, missing
	}
	if len(names) != len(files) {
		return files, manifest, fmt.Errorf("%w: package contents changed during inspection", errInvalidPackage)
	}
	return files, manifest, nil
}

func checkPackageParents(path string) error {
	for parent := filepath.Dir(path); parent != path; parent = filepath.Dir(path) {
		info, err := os.Lstat(parent)
		if err != nil {
			return err
		}
		if !info.IsDir() || isLink(info) {
			return fmt.Errorf("%w: package path has a linked or non-directory parent", errInvalidPackage)
		}
		path = parent
	}
	return nil
}

func readPackageFile(ctx context.Context, root *os.Root, name string, max int64) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	before, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() || isLink(before) || before.Size() <= 0 || before.Size() > max {
		return nil, fmt.Errorf("%w: expected a nonempty, unlinked regular file of at most %d bytes", errInvalidPackage, max)
	}
	file, err := openPackageFile(root, name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !sameRegularFile(before, opened) {
		return nil, fmt.Errorf("%w: file changed while opening", errInvalidPackage)
	}
	if err := checkSingleLink(file, opened); err != nil {
		return nil, err
	}
	data := make([]byte, int(opened.Size()))
	for offset := 0; offset < len(data); {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		end := min(offset+64<<10, len(data))
		if _, err := io.ReadFull(file, data[offset:end]); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return nil, fmt.Errorf("%w: file was truncated during inspection", errInvalidPackage)
			}
			return nil, err
		}
		offset = end
	}
	current, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !sameRegularFile(opened, current) {
		return nil, fmt.Errorf("%w: file changed during inspection", errInvalidPackage)
	}
	if err := checkSingleLink(file, current); err != nil {
		return nil, err
	}
	return data, nil
}

func sameRegularFile(before, after os.FileInfo) bool {
	return after.Mode().IsRegular() && !isLink(after) && os.SameFile(before, after) &&
		before.Size() == after.Size() && before.ModTime().Equal(after.ModTime())
}
