package vhdx

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	metadata "clouddesktop/shared/vhdx"
)

const (
	logOffset      = 1 * MiB
	logLength      = 1 * MiB
	metadataOffset = 2 * MiB
	metadataLength = 1 * MiB
	batOffset      = 3 * MiB

	DefaultCreator = "CloudOS tci-vhdx"
)

// ParentSpec describes the parent recorded in a differencing disk.
type ParentSpec struct {
	DataWriteGUID     GUID
	RelativePath      string
	AbsoluteWin32Path string
	VolumePath        string
}

type CreateOptions struct {
	VirtualDiskSize    uint64
	BlockSize          uint32
	LogicalSectorSize  uint32
	PhysicalSectorSize uint32
	VirtualDiskID      GUID // zero means generate a random ID
	DataWriteGUID      GUID // zero means generate a random ID
	FileWriteGUID      GUID // zero means generate a random ID
	Creator            string
	Parent             *ParentSpec
}

// Create writes a new, empty dynamic (Parent == nil) or differencing VHDX.
// It refuses to overwrite an existing file.
func Create(path string, opts CreateOptions) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	if err := writeImage(f, opts); err != nil {
		f.Close()
		os.Remove(path)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(path)
		return err
	}
	return nil
}

type DiffOptions struct {
	BlockSize         uint32 // default DefaultDifferencingBlockSize
	AbsoluteWin32Path string // optional; recorded in the parent locator
	Creator           string
	Overwrite         bool // atomically replace an existing child
	NewVirtualDiskID  bool // default inherits the parent's virtual disk ID
}

// CreateDifferencing creates an empty child of parentPath at childPath. The
// child is written to a temporary file and renamed into place, so an existing
// child is never left half-written.
func CreateDifferencing(parentPath, childPath string, opts DiffOptions) (*Info, error) {
	parent, err := Inspect(parentPath)
	if err != nil {
		return nil, fmt.Errorf("inspect parent: %w", err)
	}
	if parent.HasPendingLog() {
		return nil, errors.New("parent has an unreplayed log; open it read-write once in Windows or qemu-img check -r all before creating children")
	}
	absParent, err := filepath.Abs(parentPath)
	if err != nil {
		return nil, err
	}
	absChild, err := filepath.Abs(childPath)
	if err != nil {
		return nil, err
	}
	if sameFile(absParent, absChild) {
		return nil, errors.New("child path must differ from parent path")
	}
	if !opts.Overwrite {
		if _, err := os.Lstat(absChild); err == nil {
			return nil, fmt.Errorf("%s already exists (use overwrite to replace it)", childPath)
		}
	}
	relative, err := relativeParentPath(absChild, absParent)
	if err != nil {
		return nil, err
	}
	absWin32 := opts.AbsoluteWin32Path
	if absWin32 == "" && runtime.GOOS == "windows" {
		absWin32 = absParent
	}
	blockSize := opts.BlockSize
	if blockSize == 0 {
		blockSize = DefaultDifferencingBlockSize
	}
	diskID := parent.VirtualDiskID
	if opts.NewVirtualDiskID {
		diskID = GUID{}
	}
	createOpts := CreateOptions{
		VirtualDiskSize:    parent.VirtualDiskSize,
		BlockSize:          blockSize,
		LogicalSectorSize:  parent.LogicalSectorSize,
		PhysicalSectorSize: parent.PhysicalSectorSize,
		VirtualDiskID:      diskID,
		Creator:            opts.Creator,
		Parent: &ParentSpec{
			DataWriteGUID:     parent.DataWriteGUID,
			RelativePath:      relative,
			AbsoluteWin32Path: absWin32,
		},
	}

	tmp, err := os.CreateTemp(filepath.Dir(absChild), "."+filepath.Base(absChild)+".*.tmp")
	if err != nil {
		return nil, err
	}
	tmpName := tmp.Name()
	cleanup := func() { os.Remove(tmpName) }
	if err := writeImage(tmp, createOpts); err != nil {
		tmp.Close()
		cleanup()
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return nil, err
	}
	if err := VerifyChild(absParent, tmpName); err != nil {
		cleanup()
		return nil, fmt.Errorf("self-check of new child failed: %w", err)
	}
	if !opts.Overwrite {
		if _, err := os.Lstat(absChild); err == nil {
			cleanup()
			return nil, fmt.Errorf("%s appeared while creating child", childPath)
		}
	}
	if err := os.Rename(tmpName, absChild); err != nil {
		cleanup()
		return nil, err
	}
	syncDir(filepath.Dir(absChild))
	return Inspect(absChild)
}

// VerifyChild checks that childPath is a differencing disk whose geometry and
// parent linkage match the current state of parentPath.
func VerifyChild(parentPath, childPath string) error {
	parent, err := Inspect(parentPath)
	if err != nil {
		return fmt.Errorf("inspect parent: %w", err)
	}
	child, err := Inspect(childPath)
	if err != nil {
		return fmt.Errorf("inspect child: %w", err)
	}
	if !child.HasParent {
		return errors.New("child is not a differencing disk")
	}
	linkage, err := child.Parent.Linkage()
	if err != nil {
		return err
	}
	if linkage != parent.DataWriteGUID {
		return fmt.Errorf("child parent_linkage %s does not match parent DataWriteGuid %s (parent was modified)", linkage, parent.DataWriteGUID)
	}
	if child.VirtualDiskSize != parent.VirtualDiskSize {
		return fmt.Errorf("virtual size mismatch: child %d, parent %d", child.VirtualDiskSize, parent.VirtualDiskSize)
	}
	if child.LogicalSectorSize != parent.LogicalSectorSize || child.PhysicalSectorSize != parent.PhysicalSectorSize {
		return errors.New("sector size mismatch between child and parent")
	}
	return nil
}

func sameFile(a, b string) bool {
	if strings.EqualFold(filepath.Clean(a), filepath.Clean(b)) && runtime.GOOS == "windows" {
		return true
	}
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	sa, errA := os.Stat(a)
	sb, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(sa, sb)
}

// relativeParentPath returns the Windows-style relative path from the child's
// directory to the parent, e.g. `.\base.vhdx` or `..\images\base.vhdx`.
func relativeParentPath(absChild, absParent string) (string, error) {
	rel, err := filepath.Rel(filepath.Dir(absChild), absParent)
	if err != nil {
		return "", fmt.Errorf("parent is not reachable by a relative path: %w", err)
	}
	rel = strings.ReplaceAll(filepath.ToSlash(rel), "/", `\`)
	if !strings.HasPrefix(rel, `..\`) {
		rel = `.\` + rel
	}
	return rel, nil
}

func syncDir(dir string) {
	if runtime.GOOS == "windows" {
		return
	}
	if d, err := os.Open(dir); err == nil {
		d.Sync()
		d.Close()
	}
}

func validateCreateOptions(opts *CreateOptions) error {
	if opts.LogicalSectorSize == 0 {
		opts.LogicalSectorSize = 512
	}
	if opts.PhysicalSectorSize == 0 {
		opts.PhysicalSectorSize = 4096
	}
	if opts.BlockSize == 0 {
		if opts.Parent != nil {
			opts.BlockSize = DefaultDifferencingBlockSize
		} else {
			opts.BlockSize = DefaultDynamicBlockSize
		}
	}
	if opts.Creator == "" {
		opts.Creator = DefaultCreator
	}
	if opts.BlockSize < metadata.MinBlockSize || opts.BlockSize > metadata.MaxBlockSize || !metadata.IsPowerOfTwo(uint64(opts.BlockSize)) {
		return fmt.Errorf("block size %d must be a power of two between 1 MiB and 256 MiB", opts.BlockSize)
	}
	if opts.LogicalSectorSize != 512 && opts.LogicalSectorSize != 4096 {
		return fmt.Errorf("logical sector size %d must be 512 or 4096", opts.LogicalSectorSize)
	}
	if opts.PhysicalSectorSize != 512 && opts.PhysicalSectorSize != 4096 {
		return fmt.Errorf("physical sector size %d must be 512 or 4096", opts.PhysicalSectorSize)
	}
	const maxVirtualSize = 64 << 40
	if opts.VirtualDiskSize == 0 || opts.VirtualDiskSize > maxVirtualSize || opts.VirtualDiskSize%uint64(opts.LogicalSectorSize) != 0 {
		return fmt.Errorf("virtual disk size %d must be a positive multiple of the logical sector size up to 64 TiB", opts.VirtualDiskSize)
	}
	if opts.Parent != nil {
		if opts.Parent.DataWriteGUID.IsZero() {
			return errors.New("parent DataWriteGuid is required")
		}
		if opts.Parent.RelativePath == "" && opts.Parent.AbsoluteWin32Path == "" && opts.Parent.VolumePath == "" {
			return errors.New("at least one parent path is required")
		}
	}
	return nil
}

func writeImage(f *os.File, opts CreateOptions) error {
	if err := writeImageLayout(f, opts); err != nil {
		return err
	}
	return f.Sync()
}

type imageLayoutFile interface {
	WriteAt([]byte, int64) (int, error)
}

func writeImageLayout(f imageLayoutFile, opts CreateOptions) error {
	if err := validateCreateOptions(&opts); err != nil {
		return err
	}
	if opts.VirtualDiskID.IsZero() {
		id, err := NewGUID()
		if err != nil {
			return err
		}
		opts.VirtualDiskID = id
	}
	fileWriteGUID, dataWriteGUID := opts.FileWriteGUID, opts.DataWriteGUID
	if fileWriteGUID.IsZero() {
		id, err := NewGUID()
		if err != nil {
			return err
		}
		fileWriteGUID = id
	}
	if dataWriteGUID.IsZero() {
		id, err := NewGUID()
		if err != nil {
			return err
		}
		dataWriteGUID = id
	}

	hasParent := opts.Parent != nil
	batLength := metadata.AlignUp(metadata.BatEntryCount(opts.VirtualDiskSize, opts.LogicalSectorSize, opts.BlockSize, hasParent)*8, MiB)
	if batLength > 1<<32-MiB {
		return errors.New("BAT region would exceed the 4 GiB region length limit")
	}
	var zeros [64 << 10]byte
	for offset := uint64(0); offset < batOffset+batLength; offset += uint64(len(zeros)) {
		if err := writeImageBytes(f, zeros[:], int64(offset)); err != nil {
			return fmt.Errorf("allocate contiguous VHDX layout: %w", err)
		}
	}

	writeAt := func(b []byte, off int64) error {
		return writeImageBytes(f, b, off)
	}

	ident := make([]byte, 8+512)
	copy(ident, metadata.SignatureFile)
	creator := metadata.EncodeUTF16(opts.Creator)
	if len(creator) > 510 {
		creator = creator[:510]
	}
	copy(ident[8:], creator)
	if err := writeAt(ident, 0); err != nil {
		return err
	}

	for i, off := range []int64{metadata.Header1Offset, metadata.Header2Offset} {
		h := buildHeader(uint64(i+1), fileWriteGUID, dataWriteGUID)
		if err := writeAt(h, off); err != nil {
			return err
		}
	}

	rt := buildRegionTable(batLength)
	for _, off := range []int64{metadata.RegionTable1Offset, metadata.RegionTable2Offset} {
		if err := writeAt(rt, off); err != nil {
			return err
		}
	}

	meta, err := buildMetadata(opts)
	if err != nil {
		return err
	}
	if err := writeAt(meta, metadataOffset); err != nil {
		return err
	}

	return nil
}

func buildHeader(sequence uint64, fileWriteGUID, dataWriteGUID GUID) []byte {
	h := make([]byte, metadata.HeaderSize)
	copy(h, metadata.SignatureHeader)
	binary.LittleEndian.PutUint64(h[8:], sequence)
	copy(h[16:], fileWriteGUID[:])
	copy(h[32:], dataWriteGUID[:])
	// LogGuid (48:64) stays zero: no log to replay.
	binary.LittleEndian.PutUint16(h[64:], 0) // LogVersion
	binary.LittleEndian.PutUint16(h[66:], 1) // Version
	binary.LittleEndian.PutUint32(h[68:], logLength)
	binary.LittleEndian.PutUint64(h[72:], logOffset)
	binary.LittleEndian.PutUint32(h[4:], metadata.ChecksumAt(h, 4))
	return h
}

func buildRegionTable(batLength uint64) []byte {
	rt := make([]byte, metadata.RegionTableSize)
	copy(rt, metadata.SignatureRegion)
	binary.LittleEndian.PutUint32(rt[8:], 2)
	entries := []struct {
		guid   GUID
		offset uint64
		length uint32
	}{
		{guid: metadata.RegionBAT, offset: batOffset, length: uint32(batLength)},
		{guid: metadata.RegionMetadata, offset: metadataOffset, length: metadataLength},
	}
	for i, e := range entries {
		b := rt[16+i*32:]
		copy(b[0:16], e.guid[:])
		binary.LittleEndian.PutUint64(b[16:], e.offset)
		binary.LittleEndian.PutUint32(b[24:], e.length)
		binary.LittleEndian.PutUint32(b[28:], 1)
	}
	binary.LittleEndian.PutUint32(rt[4:], metadata.ChecksumAt(rt, 4))
	return rt
}

type metadataItem struct {
	guid  GUID
	data  []byte
	flags uint32
}

func u32(v uint32) []byte {
	b := make([]byte, 4)
	binary.LittleEndian.PutUint32(b, v)
	return b
}

func u64(v uint64) []byte {
	b := make([]byte, 8)
	binary.LittleEndian.PutUint64(b, v)
	return b
}

func buildMetadata(opts CreateOptions) ([]byte, error) {
	fileParams := make([]byte, 8)
	binary.LittleEndian.PutUint32(fileParams[0:], opts.BlockSize)
	var paramFlags uint32
	if opts.Parent != nil {
		paramFlags |= metadata.FileParamHasParent
	}
	binary.LittleEndian.PutUint32(fileParams[4:], paramFlags)

	required := uint32(metadata.MetadataFlagIsRequired)
	virtualDisk := uint32(metadata.MetadataFlagIsRequired | metadata.MetadataFlagIsVirtualDisk)
	items := []metadataItem{
		{metadata.MetaFileParameters, fileParams, required},
		{metadata.MetaVirtualDiskSize, u64(opts.VirtualDiskSize), virtualDisk},
		{metadata.MetaPage83Data, append([]byte(nil), opts.VirtualDiskID[:]...), virtualDisk},
		{metadata.MetaLogicalSectorSize, u32(opts.LogicalSectorSize), virtualDisk},
		{metadata.MetaPhysicalSectorSize, u32(opts.PhysicalSectorSize), virtualDisk},
	}
	if opts.Parent != nil {
		items = append(items, metadataItem{metadata.MetaParentLocator, buildParentLocator(opts.Parent), required})
	}

	region := make([]byte, metadataLength)
	copy(region, metadata.SignatureMetadata)
	binary.LittleEndian.PutUint16(region[10:], uint16(len(items)))
	cursor := uint64(metadata.MetadataTableSize)
	for i, item := range items {
		if cursor+uint64(len(item.data)) > metadataLength {
			return nil, errors.New("metadata items exceed the metadata region")
		}
		copy(region[cursor:], item.data)
		e := region[32+i*32:]
		copy(e[0:16], item.guid[:])
		binary.LittleEndian.PutUint32(e[16:], uint32(cursor))
		binary.LittleEndian.PutUint32(e[20:], uint32(len(item.data)))
		binary.LittleEndian.PutUint32(e[24:], item.flags)
		cursor = metadata.AlignUp(cursor+uint64(len(item.data)), 8)
	}
	return region, nil
}

func buildParentLocator(p *ParentSpec) []byte {
	type kv struct{ key, value string }
	pairs := []kv{{ParentKeyLinkage, p.DataWriteGUID.Braced()}}
	if p.RelativePath != "" {
		pairs = append(pairs, kv{ParentKeyRelativePath, p.RelativePath})
	}
	if p.VolumePath != "" {
		pairs = append(pairs, kv{ParentKeyVolumePath, p.VolumePath})
	}
	if p.AbsoluteWin32Path != "" {
		pairs = append(pairs, kv{ParentKeyAbsoluteWin32Path, p.AbsoluteWin32Path})
	}
	headerLen := 20 + 12*len(pairs)
	out := make([]byte, headerLen)
	copy(out[0:16], ParentLocatorTypeVHDX[:])
	binary.LittleEndian.PutUint16(out[18:], uint16(len(pairs)))
	for i, pair := range pairs {
		key := metadata.EncodeUTF16(pair.key)
		value := metadata.EncodeUTF16(pair.value)
		e := out[20+i*12:]
		binary.LittleEndian.PutUint32(e[0:], uint32(len(out)))
		binary.LittleEndian.PutUint16(e[8:], uint16(len(key)))
		out = append(out, key...)
		e = out[20+i*12:]
		binary.LittleEndian.PutUint32(e[4:], uint32(len(out)))
		binary.LittleEndian.PutUint16(e[10:], uint16(len(value)))
		out = append(out, value...)
	}
	return out
}
