package factorynative

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"strings"

	"clouddesktop/guestool/internal/vhdx"
)

const maxVersionChainLayers = 8

type versionSource struct {
	Name   string
	Source chainSource
}

func readVersionChain(ctx context.Context, layers []versionSource, expected [][32]byte, leaf versionSource) (parent, active *diskImage, fingerprints [][32]byte, err error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, nil, err
	}
	if len(layers) == 0 || len(layers) > maxVersionChainLayers {
		return nil, nil, nil, fmt.Errorf("invalid enrolled VHDX chain depth %d (maximum %d including the base)", len(layers), maxVersionChainLayers)
	}
	if expected != nil && len(expected) != len(layers) {
		return nil, nil, nil, maintenanceError(errors.New("missing or extra enrolled VHDX fingerprints"))
	}
	if err := validateVersionSources(layers, leaf); err != nil {
		return nil, nil, nil, err
	}
	metadata := &boundedReaderAt{ctx: ctx, remaining: quickImageBytes}
	viewBytes, payloadBytes := int64(quickActiveBytes), int64(quickActiveBytes)
	if expected == nil {
		viewBytes += logMaxBytes
		payloadBytes = viewBytes + quickActiveBytes
	}
	view := &boundedReaderAt{ctx: ctx, remaining: viewBytes}
	payload := &boundedReaderAt{ctx: ctx, remaining: payloadBytes}
	seenFiles, seenData := make(map[vhdx.GUID]bool), make(map[vhdx.GUID]bool)
	var previous *vhdx.Info
	var previousName string
	fingerprints = make([][32]byte, len(layers))
	for index := range len(layers) + 1 {
		immutable := index < len(layers)
		file := leaf
		if immutable {
			file = layers[index]
		}
		bounded := io.NewSectionReader(file.Source.Reader, 0, file.Source.Size)
		metadataReader := versionBudgetReader{ReaderAt: bounded, budget: metadata}
		var source io.ReaderAt = metadataReader
		digest := sha256.New()
		if immutable {
			source = fingerprintReader{source, digest}
		}
		info, err := readEnvelope(source, file.Source.Size)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("%s: %w", file.Name, err)
		}
		if previous != nil {
			if err := checkVersionLineage(previousName, previous, info); err != nil {
				return nil, nil, nil, fmt.Errorf("%s: %w", file.Name, err)
			}
		}
		if seenFiles[info.FileWriteGUID] || seenData[info.DataWriteGUID] {
			return nil, nil, nil, fmt.Errorf("%s: repeated VHDX write GUID in enrolled chain", file.Name)
		}
		seenFiles[info.FileWriteGUID], seenData[info.DataWriteGUID] = true, true
		isTemplate := !immutable && (file.Name == blankName || strings.HasPrefix(file.Name, "blank-"))
		disk, err := loadDiskImage(source, info, parent, isTemplate)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("%s: %w", file.Name, err)
		}
		if immutable {
			if err := fingerprintVersionBitmaps(source, disk); err != nil {
				return nil, nil, nil, fmt.Errorf("%s: %w", file.Name, err)
			}
			copy(fingerprints[index][:], digest.Sum(nil))
			if expected != nil && fingerprints[index] != expected[index] {
				return nil, nil, nil, maintenanceError(fmt.Errorf("%s: immutable VHDX metadata fingerprint changed", file.Name))
			}
		}
		disk.reader = versionBudgetReader{ReaderAt: bounded, budget: payload}
		disk.viewBudget = view
		if immutable {
			parent, previous, previousName = disk, info, file.Name
		} else {
			active = disk
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, nil, err
	}
	return parent, active, fingerprints, nil
}

func validateVersionSources(layers []versionSource, leaf versionSource) error {
	seen := make(map[string]bool)
	for index, file := range layers {
		if (index == 0 && file.Name != baseName) || (index > 0 && !numberedVersionName(file.Name, "version-")) || seen[file.Name] {
			return fmt.Errorf("unexpected or repeated enrolled VHDX name %q", file.Name)
		}
		if file.Source.Reader == nil {
			return fmt.Errorf("missing VHDX source for %s", file.Name)
		}
		seen[file.Name] = true
	}
	if seen[leaf.Name] || (leaf.Name != activeName && leaf.Name != blankName &&
		!numberedVersionName(leaf.Name, "version-") && !numberedVersionName(leaf.Name, "blank-") && !generatedVersionLeaf(leaf.Name)) {
		return fmt.Errorf("unexpected or repeated leaf VHDX name %q", leaf.Name)
	}
	if leaf.Source.Reader == nil {
		return fmt.Errorf("missing VHDX source for %s", leaf.Name)
	}
	return nil
}

func generatedVersionLeaf(name string) bool {
	prefix, rest, ok := strings.Cut(name, "-")
	if !ok || (prefix != "draft" && prefix != "stage") {
		return false
	}
	identifier, ok := strings.CutSuffix(rest, ".vhdx")
	if !ok || len(identifier) != 32 {
		return false
	}
	for index := range len(identifier) {
		if !strings.ContainsRune("0123456789abcdef", rune(identifier[index])) {
			return false
		}
	}
	return true
}

func numberedVersionName(name, prefix string) bool {
	number, ok := strings.CutPrefix(name, prefix)
	if !ok {
		return false
	}
	number, ok = strings.CutSuffix(number, ".vhdx")
	if !ok || len(number) < 1 || len(number) > 9 || number[0] == '0' {
		return false
	}
	for index := range len(number) {
		if number[index] < '0' || number[index] > '9' {
			return false
		}
	}
	return true
}

func checkVersionLineage(parentName string, parent, child *vhdx.Info) error {
	if !child.HasParent || child.LeaveBlocksAllocated || child.Parent == nil || child.HasPendingLog() || child.Parent.LocatorType != vhdx.ParentLocatorTypeVHDX ||
		child.VirtualDiskSize != parent.VirtualDiskSize || child.VirtualDiskID != parent.VirtualDiskID ||
		child.LogicalSectorSize != parent.LogicalSectorSize || child.PhysicalSectorSize != parent.PhysicalSectorSize {
		return fmt.Errorf("child geometry, virtual disk ID or log does not match enrolled parent %s", parentName)
	}
	entries := child.Parent.Entries
	linkage := entries[vhdx.ParentKeyLinkage]
	if !strings.EqualFold(linkage, parent.DataWriteGUID.Braced()) && !strings.EqualFold(linkage, parent.DataWriteGUID.String()) {
		return fmt.Errorf("child parent_linkage does not match %s DataWriteGuid", parentName)
	}
	if rel := entries[vhdx.ParentKeyRelativePath]; rel != parentName && rel != `.\`+parentName {
		return fmt.Errorf("child must locate same-directory enrolled parent %s", parentName)
	}
	for key, value := range entries {
		switch key {
		case vhdx.ParentKeyLinkage, vhdx.ParentKeyRelativePath:
		case vhdx.ParentKeyAbsoluteWin32Path:
			const directory = `:\CloudOS\Boot\`
			if len(value) != 1+len(directory)+len(parentName) || !strings.EqualFold(value[1:1+len(directory)], directory) ||
				!strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ", rune(value[0])) || value[1+len(directory):] != parentName {
				return fmt.Errorf("child absolute fallback must name enrolled parent %s in CloudOS Boot", parentName)
			}
		default:
			return fmt.Errorf("unsupported VHDX parent locator %q", key)
		}
	}
	return nil
}

func fingerprintVersionBitmaps(source io.ReaderAt, disk *diskImage) error {
	if disk.parent == nil {
		return nil
	}
	blocks := (disk.size + disk.block - 1) / disk.block
	chunks := (blocks + disk.ratio - 1) / disk.ratio
	var bitmap []byte
	for chunk := range chunks {
		entry := disk.bat[(chunk+1)*(disk.ratio+1)-1]
		if entry == 0 {
			continue
		}
		if bitmap == nil {
			bitmap = make([]byte, mib)
		}
		if err := readAt(source, bitmap, entry&batOffsetMask); err != nil {
			return fmt.Errorf("read immutable sector bitmap: %w", err)
		}
	}
	return nil
}

func certifyVersionVolume(image *diskImage, expected [32]byte) (partition, error) {
	part, digest, err := windowsVolume(image)
	if err != nil {
		return partition{}, fmt.Errorf("effective Windows GPT or NTFS identity: %w", err)
	}
	if digest != expected {
		return partition{}, errors.New("effective Windows GPT or NTFS identity differs from the sealed baseline")
	}
	return part, image.versionReadBudgetError()
}

func (image *diskImage) versionReadBudgetError() error {
	if reader, ok := image.reader.(versionBudgetReader); ok {
		if err := reader.budget.ctx.Err(); err != nil {
			return err
		}
		if reader.budget.exhausted.Load() || image.viewBudget.exhausted.Load() {
			return maintenanceError(errors.New("effective Windows VHDX exceeded its bounded read budget"))
		}
	}
	return nil
}

type versionBudgetReader struct {
	io.ReaderAt
	budget *boundedReaderAt
}

func (reader versionBudgetReader) ReadAt(target []byte, offset int64) (int, error) {
	if err := reader.budget.reserve(len(target)); err != nil {
		return 0, err
	}
	return reader.ReaderAt.ReadAt(target, offset)
}
