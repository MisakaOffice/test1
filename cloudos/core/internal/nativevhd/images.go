package nativevhd

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"

	"clouddesktop/cloudos/core/internal/vhdx"
)

const (
	legacyBaseFile     = "base.vhdx"
	baseManifest       = "base.json"
	baseImportName     = ".base-import.json"
	baseStageName      = ".incoming-base.vhdx"
	maxVirtualSize     = 64 << 40
	workingBlockSize   = vhdx.DefaultDifferencingBlockSize
	conversionOverhead = 16 * vhdx.MiB
)

var digestPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)

type baseImage struct {
	path, digest string
	info         *vhdx.Info
}

type baseRecord struct {
	Schema      int    `json:"schema"`
	SystemID    string `json:"system_id"`
	Version     string `json:"version"`
	SHA256      string `json:"sha256"`
	Bytes       int64  `json:"bytes"`
	VirtualSize uint64 `json:"virtual_size"`
	DataGUID    string `json:"data_write_guid"`
}

type childImage struct {
	*vhdx.Info
	props              fileProperties
	stat               fs.FileInfo
	allocatedVHDXBytes uint64
}

func (cache *store) loadBase(ctx context.Context, selection Selection) (baseImage, error) {
	key := selection.BaseKey()
	if base, ok := cache.verified[key]; ok {
		return base, nil
	}
	if cache.bases == nil {
		return baseImage{}, ErrNotCached
	}
	dir, err := subdirectory(cache.bases, key, false)
	if errors.Is(err, fs.ErrNotExist) {
		return baseImage{}, cache.missingBase(selection)
	}
	if err != nil {
		return baseImage{}, err
	}
	defer dir.Close()
	if err := rejectLegacyBase(dir); err != nil {
		return baseImage{}, err
	}
	var record baseRecord
	if err := readJSON(dir, baseManifest, &record); errors.Is(err, fs.ErrNotExist) {
		return baseImage{}, cache.missingBase(selection)
	} else if err != nil {
		return baseImage{}, fmt.Errorf("read immutable base manifest: %w", err)
	}
	if err := record.validate(selection); err != nil {
		return baseImage{}, err
	}
	name := baseFileName(selection)
	var base baseImage
	if cache.fullVerification {
		base, err = readBase(ctx, cache.boot, name, 0)
	} else {
		file, _, openErr := openRegular(cache.boot, name, os.O_RDONLY, 1)
		if openErr != nil {
			return baseImage{}, openErr
		}
		defer file.Close()
		base.path, base.digest = file.Name(), record.SHA256
		base.info, err = inspectFixed(file)
	}
	if err != nil {
		return baseImage{}, err
	}
	if !record.matches(base) {
		return baseImage{}, errors.New("immutable base digest or geometry does not match the manifest")
	}
	cache.verified[key] = base
	return base, nil
}

func (cache *store) missingBase(selection Selection) error {
	if exists, err := present(cache.boot, baseFileName(selection)); err != nil {
		return err
	} else if exists {
		return errors.New("unregistered sibling VHDX parent exists; refusing to use or replace it")
	}
	return ErrNotCached
}

func rejectLegacyBase(dir *os.Root) error {
	if exists, err := present(dir, legacyBaseFile); err != nil {
		return err
	} else if exists {
		return ErrLegacyLayout
	}
	return nil
}

func (record baseRecord) selection() Selection {
	return Selection{SystemID: record.SystemID, Version: record.Version, Role: "guest"}
}

func (record baseRecord) validate(selection Selection) error {
	if record.Schema == 1 {
		return ErrLegacyLayout
	}
	guid, err := vhdx.ParseGUID(record.DataGUID)
	if record.Schema != bootLayout || !selection.valid() || record.SystemID != selection.SystemID || record.Version != selection.Version ||
		!digestPattern.MatchString(record.SHA256) || record.Bytes <= 0 || record.VirtualSize == 0 || record.VirtualSize > maxVirtualSize ||
		err != nil || guid.IsZero() || guid.String() != record.DataGUID {
		return errors.New("immutable base manifest does not match the selected version")
	}
	return nil
}

func (record baseRecord) matches(base baseImage) bool {
	return record.SHA256 == base.digest && record.Bytes == base.info.FileSize && record.VirtualSize == base.info.VirtualDiskSize && record.DataGUID == base.info.DataWriteGUID.String()
}

func readBase(ctx context.Context, dir *os.Root, name string, allocationLimit uint64) (baseImage, error) {
	flags := os.O_RDONLY
	if allocationLimit != 0 {
		flags = os.O_RDWR
	}
	file, props, err := openRegular(dir, name, flags, 1)
	if err != nil {
		return baseImage{}, err
	}
	defer file.Close()
	info, err := fixedInfo(ctx, file)
	if err != nil {
		return baseImage{}, err
	}
	if allocationLimit != 0 {
		if uint64(info.FileSize) > allocationLimit {
			return baseImage{}, errors.New("staged VHDX exceeds its reserved allocation")
		}
		if err := materializeFile(ctx, file, props, info.FileSize); err != nil {
			return baseImage{}, fmt.Errorf("materialize fixed base: %w", err)
		}
		stat, err := file.Stat()
		if err != nil {
			return baseImage{}, err
		}
		props, err = properties(file, stat)
		if err != nil {
			return baseImage{}, err
		}
	}
	if props.sparse || props.allocated < uint64(info.FileSize) {
		return baseImage{}, errors.New("cached base is not fully allocated on its host filesystem")
	}
	digest := sha256.New()
	if count, err := io.Copy(digest, contextReader{ctx, file}); err != nil || count != info.FileSize {
		return baseImage{}, errors.Join(err, errors.New("could not read the complete base for its digest"))
	}
	return baseImage{path: file.Name(), digest: fmt.Sprintf("%x", digest.Sum(nil)), info: info}, ctx.Err()
}

// fixedInfo inspects a standalone base VHDX: either a fixed image whose
// payload blocks are all present, or a dynamic image whose blocks are
// NotPresent, Zero or FullyPresent. Absent dynamic blocks read as zero.
func fixedInfo(ctx context.Context, file *os.File) (*vhdx.Info, error) {
	info, err := inspectFixed(file)
	if err != nil {
		return nil, err
	}
	if err := checkFixedBAT(ctx, file, info); err != nil {
		return nil, fmt.Errorf("invalid base VHDX allocation: %w", err)
	}
	return info, nil
}

func inspectFixed(file *os.File) (*vhdx.Info, error) {
	info, err := vhdx.Inspect(file.Name())
	if err != nil {
		return nil, err
	}
	if info.HasParent || info.Parent != nil || info.DataWriteGUID.IsZero() || info.VirtualDiskSize > maxVirtualSize {
		return nil, errors.New("base must be a standalone fixed or dynamic VHDX")
	}
	if info.HasPendingLog() {
		return nil, errors.New("base has a pending VHDX log")
	}
	return info, nil
}

func checkFixedBAT(ctx context.Context, file *os.File, info *vhdx.Info) error {
	return checkAllocation(ctx, file, info, true, nil)
}

// checkAllocation validates the BAT of a standalone base (base=true) or a
// differencing child. A fixed base must have every payload block present; a
// dynamic base may leave blocks NotPresent or Zero but never Undefined,
// Unmapped or PartiallyPresent.
func checkAllocation(ctx context.Context, file *os.File, info *vhdx.Info, base bool, allocated *uint64) error {
	size, blockSize := uint64(info.FileSize), uint64(info.BlockSize)
	fixed := base && info.LeaveBlocksAllocated
	if fixed && info.VirtualDiskSize > size-vhdx.MiB {
		return errors.New("file is too small for fixed payload blocks")
	}
	type extent struct{ offset, end uint64 }
	var extents []extent
	add := func(offset, length uint64) error {
		if length == 0 || offset > size || length > size-offset {
			return fmt.Errorf("extent %#x + %d lies outside the file", offset, length)
		}
		extents = append(extents, extent{offset, offset + length})
		if allocated != nil {
			*allocated += length
		}
		return nil
	}
	for _, region := range [][2]uint64{{0, vhdx.MiB}, {info.LogOffset, uint64(info.LogLength)}, {info.BATOffset, uint64(info.BATLength)}, {info.MetadataOffset, uint64(info.MetadataLength)}} {
		if region[0]%vhdx.MiB != 0 || region[1]%vhdx.MiB != 0 {
			return errors.New("misaligned VHDX region")
		}
		if err := add(region[0], region[1]); err != nil {
			return err
		}
	}
	count := divideUp(info.VirtualDiskSize, blockSize)
	ratio := uint64(info.LogicalSectorSize) * (1 << 23) / blockSize
	reader := bufio.NewReaderSize(io.NewSectionReader(file, int64(info.BATOffset), int64(info.BATLength)), 64*vhdx.KiB)
	var entry [8]byte
	readEntry := func() (uint64, uint64, error) {
		if _, err := io.ReadFull(reader, entry[:]); err != nil {
			return 0, 0, err
		}
		value := binary.LittleEndian.Uint64(entry[:])
		offset := value &^ uint64(vhdx.MiB-1)
		return value - offset, offset, nil
	}
	for start := uint64(0); start < count; start += ratio {
		if err := ctx.Err(); err != nil {
			return err
		}
		entries := min(ratio, count-start)
		if !base {
			entries = ratio
		}
		partiallyPresent := false
		for index := start; index < start+entries; index++ {
			state, offset, err := readEntry()
			if err != nil {
				return err
			}
			if fixed && state != vhdx.PayloadBlockFullyPresent {
				return fmt.Errorf("payload block %d is not fully present", index)
			}
			if base && (state != vhdx.PayloadBlockFullyPresent && state != vhdx.PayloadBlockNotPresent && state != vhdx.PayloadBlockZero ||
				state != vhdx.PayloadBlockFullyPresent && offset != 0) {
				return fmt.Errorf("payload block %d of a dynamic base has indeterminate state %d", index, state)
			}
			if index >= count && (state != vhdx.PayloadBlockNotPresent || offset != 0) {
				return errors.New("unused payload block is not empty")
			}
			switch state {
			case vhdx.PayloadBlockPartiallyPresent:
				partiallyPresent = true
				fallthrough
			case vhdx.PayloadBlockFullyPresent:
				if err := add(offset, min(blockSize, info.VirtualDiskSize-index*blockSize)); err != nil {
					return fmt.Errorf("payload block %d: %w", index, err)
				}
			case vhdx.PayloadBlockNotPresent, vhdx.PayloadBlockUndefined, vhdx.PayloadBlockZero, vhdx.PayloadBlockUnmapped:
			default:
				return fmt.Errorf("unsupported state of payload block %d", index)
			}
		}
		if !base || start+entries < count {
			state, offset, err := readEntry()
			if err != nil {
				return err
			}
			switch {
			case !base && state == vhdx.SectorBitmapBlockPresent:
				if err := add(offset, vhdx.MiB); err != nil {
					return err
				}
			case state == vhdx.SectorBitmapBlockNotPresent && offset == 0 && !partiallyPresent:
			default:
				return errors.New("invalid VHDX sector bitmap entry")
			}
		}
	}
	slices.SortFunc(extents, func(left, right extent) int {
		if left.offset < right.offset {
			return -1
		}
		if left.offset > right.offset {
			return 1
		}
		return 0
	})
	for index := 1; index < len(extents); index++ {
		if extents[index].offset < extents[index-1].end {
			return errors.New("overlapping VHDX regions or blocks")
		}
	}
	return ctx.Err()
}

func baseFileName(selection Selection) string { return "base-" + selection.BaseKey() + ".vhdx" }

func relativeBase(selection Selection) string { return `.\` + baseFileName(selection) }

func parkedName(selection Selection) string {
	return selection.BaseKey() + "-" + selection.Role + ".work.vhdx"
}

func blankName(selection Selection) string {
	return selection.BaseKey() + "-" + selection.Role + ".blank.vhdx"
}

func (cache *store) inspectChild(name string, maxLinks uint64) (*childImage, error) {
	file, props, err := openRegular(cache.boot, name, os.O_RDONLY, maxLinks)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	stat, err := file.Stat()
	if err != nil {
		return nil, err
	}
	info, err := vhdx.Inspect(file.Name())
	if err != nil {
		return nil, err
	}
	if info.HasPendingLog() {
		return nil, fmt.Errorf("%q has a pending VHDX log", name)
	}
	if !info.HasParent || info.LeaveBlocksAllocated || info.DataWriteGUID.IsZero() || info.VirtualDiskSize > maxVirtualSize {
		return nil, fmt.Errorf("%q is not a valid working differencing VHDX", name)
	}
	return &childImage{Info: info, props: props, stat: stat}, nil
}

func (cache *store) checkChildAllocation(ctx context.Context, name string, child *childImage, links uint64) error {
	file, _, err := openRegular(cache.boot, name, os.O_RDONLY, links)
	if err != nil {
		return err
	}
	defer file.Close()
	stat, err := file.Stat()
	if err != nil {
		return err
	}
	if !sameSnapshot(child.stat, stat) {
		return fmt.Errorf("%q changed before checking VHDX allocation", name)
	}
	var allocated uint64
	if err := checkAllocation(ctx, file, child.Info, false, &allocated); err != nil {
		return fmt.Errorf("invalid VHDX allocation in %q: %w", name, err)
	}
	child.allocatedVHDXBytes = allocated
	return nil
}

func (cache *store) verifyChild(selection Selection, base baseImage, name string, maxLinks uint64) (*childImage, error) {
	if base.path != cache.bootPath(baseFileName(selection)) {
		return nil, errors.New("VHDX parent is not the registered Boot sibling")
	}
	child, err := cache.inspectChild(name, maxLinks)
	if err != nil {
		return nil, err
	}
	entries := child.Parent.Entries
	if strings.HasPrefix(strings.ToLower(entries[vhdx.ParentKeyRelativePath]), `..\bases\`) {
		return nil, fmt.Errorf("%q has the old base locator: %w", name, ErrLegacyLayout)
	}
	if entries[vhdx.ParentKeyRelativePath] != relativeBase(selection) || len(entries) != 2 {
		return nil, fmt.Errorf("%q does not have the expected relative base locator", name)
	}
	if err := vhdx.VerifyChild(base.path, cache.bootPath(name)); err != nil {
		return nil, fmt.Errorf("%q failed base linkage verification: %w", name, err)
	}
	return child, nil
}

func (cache *store) blank(ctx context.Context, selection Selection, base baseImage, create bool) (*childImage, error) {
	name := blankName(selection)
	child, err := cache.verifyChild(selection, base, name, 1)
	if create && errors.Is(err, fs.ErrNotExist) {
		stage := name + ".tmp"
		if err := removeStage(cache.boot, stage); err != nil {
			return nil, err
		}
		defer removeStage(cache.boot, stage)
		if err := cache.createChild(ctx, selection, stage, base.info, workingBlockSize); err != nil {
			return nil, err
		}
		if err := sealFile(cache.boot, stage); err != nil {
			return nil, err
		}
		if err := cache.boot.Rename(stage, name); err != nil {
			return nil, err
		}
		if err := syncDirectory(cache.boot); err != nil {
			return nil, err
		}
		child, err = cache.verifyChild(selection, base, name, 1)
	}
	if err != nil {
		return nil, err
	}
	if child.BlockSize != workingBlockSize || child.FileSize != int64(childMetadata(child.VirtualDiskSize, child.LogicalSectorSize, child.BlockSize)) {
		return nil, errors.New("blank VHDX no longer has its original geometry")
	}
	if !cache.fullVerification {
		return child, ctx.Err()
	}
	file, _, err := openRegular(cache.boot, name, os.O_RDONLY, 1)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	reader := io.NewSectionReader(file, int64(child.BATOffset), int64(child.BATLength))
	buffer := make([]byte, 64*vhdx.KiB)
	for {
		count, err := (contextReader{ctx, reader}).Read(buffer)
		if slices.ContainsFunc(buffer[:count], func(value byte) bool { return value != 0 }) {
			return nil, errors.New("blank VHDX has allocated payload or bitmap blocks")
		}
		if errors.Is(err, io.EOF) {
			return child, nil
		}
		if err != nil {
			return nil, err
		}
	}
}

func (cache *store) createChild(ctx context.Context, selection Selection, name string, base *vhdx.Info, blockSize uint32) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := vhdx.Create(cache.bootPath(name), vhdx.CreateOptions{
		VirtualDiskSize: base.VirtualDiskSize, VirtualDiskID: base.VirtualDiskID, BlockSize: blockSize,
		LogicalSectorSize: base.LogicalSectorSize, PhysicalSectorSize: base.PhysicalSectorSize,
		Parent: &vhdx.ParentSpec{DataWriteGUID: base.DataWriteGUID, RelativePath: relativeBase(selection)},
	}); err != nil {
		return err
	}
	file, props, err := openRegular(cache.boot, name, os.O_RDWR, 1)
	if err != nil {
		return err
	}
	defer file.Close()
	return materializeFile(ctx, file, props, int64(childMetadata(base.VirtualDiskSize, base.LogicalSectorSize, blockSize)))
}

func materializeFile(ctx context.Context, file *os.File, props fileProperties, size int64) error {
	if props.allocated < uint64(size) || props.sparse {
		buffer := make([]byte, vhdx.MiB)
		for offset := int64(0); offset < size; {
			if err := ctx.Err(); err != nil {
				return err
			}
			chunk := buffer[:min(int64(len(buffer)), size-offset)]
			if _, err := file.ReadAt(chunk, offset); err != nil {
				return err
			}
			if _, err := file.WriteAt(chunk, offset); err != nil {
				return err
			}
			offset += int64(len(chunk))
		}
		if props.sparse {
			if err := clearSparse(file); err != nil {
				return err
			}
		}
	}
	return file.Sync()
}

func divideUp(value, unit uint64) uint64 { return (value + unit - 1) / unit }

func childMetadata(size uint64, sector, block uint32) uint64 {
	chunks := divideUp(size, uint64(sector)*(1<<23))
	entries := chunks * (uint64(sector)*(1<<23)/uint64(block) + 1)
	return (3 + divideUp(entries*8, vhdx.MiB)) * vhdx.MiB
}

func childSpace(size uint64, sector, block uint32) uint64 {
	return childMetadata(size, sector, block) + divideUp(size, uint64(block))*uint64(block) + divideUp(size, uint64(sector)*(1<<23))*vhdx.MiB
}

func (cache *store) growth(child *childImage) uint64 {
	if child == nil {
		return 0
	}
	limit := childSpace(child.VirtualDiskSize, child.LogicalSectorSize, child.BlockSize)
	allocated := child.allocatedVHDXBytes
	if allocated == 0 {
		allocated = childMetadata(child.VirtualDiskSize, child.LogicalSectorSize, child.BlockSize)
	}
	if child.props.allocated < uint64(child.FileSize) {
		allocated -= min(allocated, uint64(child.FileSize)-child.props.allocated)
	}
	return limit - min(limit, allocated)
}

func (cache *store) importBase(ctx context.Context, selection Selection, sourcePath string, oldGrowth uint64) (baseImage, error) {
	source, err := cache.openSource(sourcePath)
	if err != nil {
		return baseImage{}, err
	}
	defer source.close()
	size, sector, allocation, qcow, err := source.geometry(ctx)
	if err != nil {
		return baseImage{}, err
	}
	if err := removeStage(cache.boot, baseStageName); err != nil {
		return baseImage{}, err
	}
	defer func() {
		if exists, err := present(cache.boot, baseImportName); err == nil && !exists {
			_ = removeStage(cache.boot, baseStageName)
		}
	}()
	initialChild := childMetadata(size, sector, workingBlockSize)
	if err := cache.need(allocation + initialChild + max(oldGrowth, childSpace(size, sector, workingBlockSize))); err != nil {
		return baseImage{}, err
	}
	if qcow {
		if err := source.convert(ctx, cache.bootPath(baseStageName)); err != nil {
			return baseImage{}, err
		}
	} else if err := source.copyFixed(ctx, cache.boot, baseStageName, int64(allocation)); err != nil {
		return baseImage{}, err
	}
	base, err := readBase(ctx, cache.boot, baseStageName, allocation)
	if err != nil {
		return baseImage{}, err
	}
	if base.info.VirtualDiskSize != size || base.info.LogicalSectorSize != sector || uint64(base.info.FileSize) > allocation {
		return baseImage{}, errors.New("staged VHDX does not match its reserved geometry")
	}
	if err := cache.need(initialChild + max(oldGrowth, childSpace(size, sector, workingBlockSize))); err != nil {
		return baseImage{}, err
	}
	if err := ctx.Err(); err != nil {
		return baseImage{}, err
	}
	record := baseRecord{Schema: bootLayout, SystemID: selection.SystemID, Version: selection.Version, SHA256: base.digest, Bytes: base.info.FileSize, VirtualSize: size, DataGUID: base.info.DataWriteGUID.String()}
	if err := writeJSON(cache.boot, baseImportName, record, false); err != nil {
		return baseImage{}, errors.Join(ErrRecoveryPending, err)
	}
	if err := cache.finishBaseImport(ctx, record, base); err != nil {
		return baseImage{}, errors.Join(ErrRecoveryPending, err)
	}
	return cache.verified[selection.BaseKey()], nil
}

func (cache *store) recoverBaseImport(ctx context.Context) error {
	var record baseRecord
	err := readJSON(cache.boot, baseImportName, &record)
	if errors.Is(err, fs.ErrNotExist) {
		return removeStage(cache.boot, baseStageName)
	}
	if err != nil {
		return errors.Join(ErrRecoveryPending, err)
	}
	if err := cache.finishBaseImport(ctx, record, baseImage{}); err != nil {
		return errors.Join(ErrRecoveryPending, err)
	}
	return nil
}

func (cache *store) finishBaseImport(ctx context.Context, record baseRecord, base baseImage) error {
	selection := record.selection()
	if err := record.validate(selection); err != nil {
		return err
	}
	name, key := baseFileName(selection), selection.BaseKey()
	staged, stageErr := present(cache.boot, baseStageName)
	installed, installErr := present(cache.boot, name)
	if err := errors.Join(stageErr, installErr); err != nil {
		return err
	}
	if staged == installed {
		return errors.New("ambiguous parent import: expected exactly one staged or installed file")
	}
	dir, err := subdirectory(cache.bases, key, true)
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := rejectLegacyBase(dir); err != nil {
		return err
	}
	var existing baseRecord
	manifestErr := readJSON(dir, baseManifest, &existing)
	if manifestErr == nil {
		if err := existing.validate(selection); err != nil {
			return err
		}
		if !installed || existing != record {
			return errors.New("parent import would replace an existing immutable manifest")
		}
	} else if !errors.Is(manifestErr, fs.ErrNotExist) {
		return manifestErr
	}
	fileName := name
	if staged {
		fileName = baseStageName
	}
	if base.path != cache.bootPath(fileName) {
		base, err = readBase(ctx, cache.boot, fileName, 0)
		if err != nil {
			return err
		}
	}
	if !record.matches(base) {
		return errors.New("parent import digest or geometry does not match the journal")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := sealFile(cache.boot, fileName); err != nil {
		return err
	}
	if staged {
		if err := cache.boot.Rename(baseStageName, name); err != nil {
			return err
		}
	}
	if err := syncDirectory(cache.boot); err != nil {
		return err
	}
	if manifestErr != nil {
		if err := writeJSON(dir, baseManifest, record, false); err != nil {
			return err
		}
	} else if err := syncDirectory(dir); err != nil {
		return err
	}
	if err := cache.boot.Remove(baseImportName); err != nil {
		return err
	}
	if err := syncDirectory(cache.boot); err != nil {
		return err
	}
	base.path = cache.bootPath(name)
	cache.verified[key] = base
	return nil
}
