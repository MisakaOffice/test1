package factorynative

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"math/bits"
	"os"
	"runtime"
	"strings"

	"clouddesktop/cloudos/core/internal/vhdx"
)

// composeVersion stages a fresh V0 child in the caller's locked, offline Boot
// directory. Layers are ordered from V0 to the immediate parent of leaf.
// The caller supplies pinned, authenticated inputs, reserves space via
// checkSpace, and owns sealing, template creation, and catalog commit.
func composeVersion(ctx context.Context, root *os.Root, name string, layers []versionSource, leaf versionSource, checkSpace func(uint64) error) (*vhdx.Info, error) {
	if root == nil || checkSpace == nil || !(numberedVersionName(name, "version-") || strings.HasPrefix(name, "stage-") && generatedVersionLeaf(name)) {
		return nil, errors.New("invalid composition output or missing space preflight")
	}
	if _, err := root.Lstat(name); !errors.Is(err, os.ErrNotExist) {
		if err == nil {
			err = os.ErrExist
		}
		return nil, fmt.Errorf("VHDX composition target %s: %w", name, err)
	}
	base, effective, baseInfo, err := compositionChain(ctx, layers, leaf)
	if err != nil {
		return nil, err
	}
	if err := prepareCompositionDiscard(ctx, effective); err != nil {
		return nil, err
	}
	block := effective.block
	for layer := effective.parent; layer != base; layer = layer.parent {
		block = min(block, layer.block)
	}
	candidates, err := compositionCandidates(ctx, base, effective, block)
	if err != nil {
		return nil, err
	}
	opts := vhdx.CreateOptions{
		VirtualDiskSize: base.size, BlockSize: uint32(block), VirtualDiskID: baseInfo.VirtualDiskID,
		LogicalSectorSize: baseInfo.LogicalSectorSize, PhysicalSectorSize: baseInfo.PhysicalSectorSize,
		Parent: &vhdx.ParentSpec{DataWriteGUID: baseInfo.DataWriteGUID, RelativePath: `.\` + baseName},
	}
	required, err := vhdx.DifferencingSize(opts, candidates.count())
	if err != nil {
		return nil, err
	}
	if err := checkSpace(required); err != nil {
		return nil, fmt.Errorf("reserve up to %d bytes for the composed VHDX: %w", required, err)
	}
	var result *vhdx.Info
	err = stageVersionComposition(ctx, root, name, func(file *os.File) error {
		expected := sha256.New()
		var inherited []byte
		if err := vhdx.WriteDifferencing(ctx, file, opts, candidates.each, func(index uint64, data []byte) (bool, error) {
			if inherited == nil {
				inherited = make([]byte, block)
			}
			offset := index * block
			parent := inherited[:len(data)]
			if err := readAt(effective, data, offset); err != nil {
				return false, err
			}
			if err := readAt(base, parent, offset); err != nil {
				return false, err
			}
			_, _ = expected.Write(data)
			return !bytes.Equal(data, parent), nil
		}); err != nil {
			return err
		}
		info, err := verifyComposedVersion(ctx, file, base, baseInfo, candidates, block, expected.Sum(nil), required)
		result = info
		return err
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func compositionChain(ctx context.Context, layers []versionSource, leaf versionSource) (*diskImage, *diskImage, *vhdx.Info, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, nil, err
	}
	if len(layers) == 0 || len(layers) > maxVersionChainLayers {
		return nil, nil, nil, errors.New("unsupported VHDX composition chain depth")
	}
	if err := validateVersionSources(layers, leaf); err != nil {
		return nil, nil, nil, err
	}
	seenFile, seenData := make(map[vhdx.GUID]bool), make(map[vhdx.GUID]bool)
	metadata := &boundedReaderAt{ctx: ctx, remaining: quickImageBytes}
	var base, parent *diskImage
	var baseInfo, previous *vhdx.Info
	var previousName string
	for index := range len(layers) + 1 {
		source := leaf
		if index < len(layers) {
			source = layers[index]
		}
		bounded := io.NewSectionReader(source.Source.Reader, 0, source.Source.Size)
		metadataReader := versionBudgetReader{ReaderAt: bounded, budget: metadata}
		info, err := readEnvelope(metadataReader, source.Source.Size)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("read composition input %s: %w", source.Name, err)
		}
		if previous != nil {
			if err := checkVersionLineage(previousName, previous, info); err != nil {
				return nil, nil, nil, fmt.Errorf("%s: %w", source.Name, err)
			}
		}
		if seenFile[info.FileWriteGUID] || seenData[info.DataWriteGUID] {
			return nil, nil, nil, fmt.Errorf("%s: repeated VHDX write GUID", source.Name)
		}
		seenFile[info.FileWriteGUID], seenData[info.DataWriteGUID] = true, true
		disk, err := loadDiskImage(metadataReader, info, parent, false)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("load composition input %s: %w", source.Name, err)
		}
		disk.reader = &compositionReader{ctx: ctx, ReaderAt: bounded}
		if previous == nil {
			base, baseInfo = disk, info
		}
		parent, previous, previousName = disk, info, source.Name
	}
	return base, parent, baseInfo, nil
}

type compositionReader struct {
	io.ReaderAt
	ctx          context.Context
	bitmapOffset uint64
	bitmap       []byte
}

func (reader *compositionReader) ReadAt(data []byte, offset int64) (int, error) {
	if err := reader.ctx.Err(); err != nil {
		return 0, err
	}
	if offset >= int64(reader.bitmapOffset) && uint64(offset)-reader.bitmapOffset < uint64(len(reader.bitmap)) && len(data) == 1 {
		data[0] = reader.bitmap[uint64(offset)-reader.bitmapOffset]
		return 1, nil
	}
	return reader.ReaderAt.ReadAt(data, offset)
}

type compositionBlocks []uint64

func (blocks compositionBlocks) count() (total uint64) {
	for _, word := range blocks {
		total += uint64(bits.OnesCount64(word))
	}
	return total
}

func (blocks compositionBlocks) each(yield func(uint64) bool) {
	for index, word := range blocks {
		for word != 0 {
			if !yield(uint64(index)*64 + uint64(bits.TrailingZeros64(word))) {
				return
			}
			word &= word - 1
		}
	}
}

// compositionCandidates selects every block that some layer above base
// overrides. Candidates are later compared byte-for-byte against the base's
// effective view, where a NotPresent block of a dynamic (sparse) base reads as
// zero, so a zero write over a base hole is dropped instead of entering V1.
func compositionCandidates(ctx context.Context, base, effective *diskImage, block uint64) (compositionBlocks, error) {
	total := (base.size + block - 1) / block
	candidates := make(compositionBlocks, (total+63)/64)
	set := func(index uint64) { candidates[index/64] |= 1 << (index % 64) }
	for disk := effective; disk != base; disk = disk.parent {
		reader := disk.reader.(*compositionReader)
		for index := range (disk.size + disk.block - 1) / disk.block {
			if index%1024 == 0 {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
			}
			entry := disk.bat[index+index/disk.ratio]
			state := entry & 7
			if state == vhdx.PayloadBlockNotPresent {
				continue
			}
			first, end := index*disk.block/block, min((index+1)*disk.block/block, total)
			for candidate := first; candidate < end; candidate++ {
				if state == vhdx.PayloadBlockPartiallyPresent {
					bitmap := disk.bat[(index/disk.ratio+1)*(disk.ratio+1)-1] & batOffsetMask
					if reader.bitmapOffset != bitmap || reader.bitmap == nil {
						if reader.bitmap == nil {
							reader.bitmap = make([]byte, mib)
						}
						if err := readAt(reader.ReaderAt, reader.bitmap, bitmap); err != nil {
							return nil, fmt.Errorf("read composition sector bitmap: %w", err)
						}
						reader.bitmapOffset = bitmap
					}
					start := (candidate * block) % (disk.ratio * disk.block)
					length := min(block, base.size-candidate*block)
					if !compositionBitmapPresent(reader.bitmap, start/disk.sector, length/disk.sector) {
						continue
					}
				}
				set(candidate)
			}
		}
	}
	return candidates, ctx.Err()
}

func compositionBitmapPresent(bitmap []byte, first, count uint64) bool {
	last := first + count
	whole := last / 8
	if first%8 != 0 {
		end := min(last, first+8-first%8)
		mask := byte((1<<(end-first))-1) << (first % 8)
		if bitmap[first/8]&mask != 0 {
			return true
		}
		first = end
		if first == last {
			return false
		}
	}
	if !allBytes(bitmap[first/8:whole], 0) {
		return true
	}
	return last%8 != 0 && bitmap[whole]&byte((1<<(last%8))-1) != 0
}

func verifyComposedVersion(ctx context.Context, file *os.File, base *diskImage, baseInfo *vhdx.Info, candidates compositionBlocks, block uint64, expected []byte, required uint64) (*vhdx.Info, error) {
	stat, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if uint64(stat.Size()) > required {
		return nil, errors.New("composed VHDX exceeded its reserved size")
	}
	reader := &compositionReader{ctx: ctx, ReaderAt: file}
	info, err := readEnvelope(reader, stat.Size())
	if err != nil {
		return nil, err
	}
	if err := checkVersionLineage(baseName, baseInfo, info); err != nil {
		return nil, err
	}
	if uint64(info.BlockSize) != block || len(info.Parent.Entries) != 2 || info.FileWriteGUID == baseInfo.FileWriteGUID || info.DataWriteGUID == baseInfo.DataWriteGUID {
		return nil, errors.New("composed VHDX geometry or parent locator differs from the staging request")
	}
	output, err := loadDiskImage(reader, info, base, false)
	if err != nil {
		return nil, err
	}
	for index := range (base.size + block - 1) / block {
		if index%1024 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		entry := output.bat[index+index/output.ratio]
		switch entry & 7 {
		case vhdx.PayloadBlockNotPresent:
		case vhdx.PayloadBlockZero, vhdx.PayloadBlockFullyPresent:
			if candidates[index/64]&(1<<(index%64)) == 0 {
				return nil, errors.New("composed VHDX changes an unselected block")
			}
		default:
			return nil, errors.New("composed VHDX has an unexpected BAT state")
		}
	}
	actual := sha256.New()
	var data []byte
	for index := range candidates.each {
		if data == nil {
			data = make([]byte, block)
		}
		offset := index * block
		part := data[:min(block, base.size-offset)]
		if err := readAt(output, part, offset); err != nil {
			return nil, err
		}
		_, _ = actual.Write(part)
	}
	if !bytes.Equal(actual.Sum(nil), expected) {
		return nil, errors.New("composed VHDX effective sectors differ from the source view")
	}
	return info, ctx.Err()
}

func stageVersionComposition(ctx context.Context, root *os.Root, name string, write func(*os.File) error) (result error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	file, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	before, err := file.Stat()
	defer func() {
		result = errors.Join(result, file.Close())
		if result == nil {
			result = errors.Join(syncCompositionDir(root), ctx.Err())
		}
		if result != nil {
			current, err := root.Lstat(name)
			if err == nil && before != nil && os.SameFile(before, current) {
				result = errors.Join(result, root.Remove(name), syncCompositionDir(root))
			} else if !errors.Is(err, os.ErrNotExist) {
				result = errors.Join(result, fmt.Errorf("cannot safely remove failed VHDX staging file %s: %v", name, err))
			}
		}
	}()
	if err != nil {
		return err
	}
	if err := write(file); err != nil {
		return err
	}
	current, err := root.Lstat(name)
	if err != nil || !os.SameFile(before, current) {
		return fmt.Errorf("composition staging file %s changed identity: %v", name, err)
	}
	return ctx.Err()
}

func syncCompositionDir(root *os.Root) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	file, err := root.Open(".")
	if err != nil {
		return err
	}
	return errors.Join(file.Sync(), file.Close())
}
