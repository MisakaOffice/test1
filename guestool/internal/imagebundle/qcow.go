package imagebundle

import (
	"bytes"
	"compress/flate"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"sync"
)

const (
	qcowMagic       = "QFI\xfb"
	qcowOffsetMask  = uint64(0x00fffffffffffe00)
	qcowCopied      = uint64(1) << 63
	qcowCompressed  = uint64(1) << 62
	qcowMaxFileSize = MaxRawSize + (4 << 30)
)

var be = binary.BigEndian

type qcowView struct {
	ctx                  context.Context
	source               io.ReaderAt
	fileSize, size       int64
	cluster, clusterBits uint64
	l1                   []byte
	refTable             []byte
	l1Offset, refOffset  uint64
	metadata             map[uint64]struct{}
	mu                   sync.Mutex
	l2, data             []byte
	l2At, dataAt         uint64
	dataValid            bool
	ref                  []byte
	refAt                uint64
}

func qcowError(message string) error { return fmt.Errorf("%w: QCOW2: %s", ErrFormat, message) }

func openQCOW(ctx context.Context, source io.ReaderAt, size int64) (*qcowView, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if size < 112 || size > qcowMaxFileSize {
		return nil, qcowError("file size is out of range")
	}
	var header [112]byte
	if err := readAt(source, header[:], 0); err != nil {
		return nil, err
	}
	if string(header[:4]) != qcowMagic {
		return nil, ErrNotBundle
	}
	if be.Uint32(header[4:]) != 3 || be.Uint64(header[8:]) != 0 || be.Uint32(header[16:]) != 0 ||
		be.Uint32(header[32:]) != 0 || be.Uint32(header[60:]) != 0 || be.Uint64(header[64:]) != 0 ||
		!allZero(header[72:96]) || be.Uint32(header[96:]) != 4 {
		return nil, qcowError("requires clean v3/zlib with no backing file, encryption, external data, snapshots or feature flags")
	}
	bits := uint64(be.Uint32(header[20:]))
	virtualSize := be.Uint64(header[24:])
	headerLength := be.Uint32(header[100:])
	if bits < 12 || bits > 21 || virtualSize < Alignment || virtualSize > MaxRawSize || virtualSize%Alignment != 0 ||
		(headerLength != 104 && headerLength != 112) || (headerLength == 112 && !allZero(header[104:])) {
		return nil, qcowError("unsupported geometry or compression type")
	}
	cluster := uint64(1) << bits
	view := &qcowView{ctx: ctx, source: source, fileSize: size, size: int64(virtualSize), cluster: cluster, clusterBits: bits,
		l1Offset: be.Uint64(header[40:]), refOffset: be.Uint64(header[48:]), metadata: make(map[uint64]struct{}),
		l2: make([]byte, cluster), data: make([]byte, cluster), ref: make([]byte, cluster)}
	if !view.span(0, cluster) {
		return nil, qcowError("truncated header cluster")
	}
	first := make([]byte, cluster)
	if err := readAt(source, first, 0); err != nil {
		return nil, err
	}
	if err := validateExtensions(first[headerLength:]); err != nil {
		return nil, err
	}
	l1Count, refClusters := uint64(be.Uint32(header[36:])), uint64(be.Uint32(header[56:]))
	l1Capacity := cluster * (cluster / 8)
	if l1Count != ceilDiv(virtualSize, l1Capacity) || refClusters == 0 || refClusters*cluster > 8<<20 {
		return nil, qcowError("invalid L1 or refcount table dimensions")
	}
	l1Span := ceilDiv(l1Count*8, cluster) * cluster
	for _, item := range [][2]uint64{{0, cluster}, {view.l1Offset, l1Span}, {view.refOffset, refClusters * cluster}} {
		for offset := item[0]; offset-item[0] < item[1]; offset += cluster {
			if err := view.addMetadata(offset); err != nil {
				return nil, err
			}
		}
	}
	view.l1 = make([]byte, l1Count*8)
	view.refTable = make([]byte, refClusters*cluster)
	for _, table := range []struct {
		data   []byte
		offset uint64
	}{{view.l1, view.l1Offset}, {view.refTable, view.refOffset}} {
		if err := readAt(source, table.data, int64(table.offset)); err != nil {
			return nil, err
		}
	}
	for entry := range slices8(view.l1) {
		if entry != 0 {
			offset := entry & qcowOffsetMask
			if offset == 0 || entry & ^(qcowCopied|qcowOffsetMask) != 0 {
				return nil, qcowError("invalid L1 entry flags")
			}
			if err := view.addMetadata(offset); err != nil {
				return nil, err
			}
		}
	}
	for entry := range slices8(view.refTable) {
		if entry != 0 {
			if err := view.addMetadata(entry); err != nil {
				return nil, err
			}
		}
	}
	for offset := range view.metadata {
		if err := view.checkRefcount(offset, true); err != nil {
			return nil, err
		}
	}
	return view, ctx.Err()
}

func slices8(data []byte) func(func(uint64) bool) {
	return func(yield func(uint64) bool) {
		for offset := 0; offset < len(data); offset += 8 {
			if !yield(be.Uint64(data[offset:])) {
				return
			}
		}
	}
}

func ceilDiv(value, divisor uint64) uint64 { return (value + divisor - 1) / divisor }

func validateExtensions(data []byte) error {
	var seenFeatures bool
	for len(data) >= 8 {
		kind, length := be.Uint32(data), uint64(be.Uint32(data[4:]))
		data = data[8:]
		if kind == 0 && length == 0 && allZero(data) {
			return nil
		}
		padded := ceilDiv(length, 8) * 8
		if kind != 0x6803f857 || seenFeatures || length == 0 || length%48 != 0 || padded > uint64(len(data)) || !allZero(data[length:padded]) {
			return qcowError("unknown, unsafe or malformed header extension")
		}
		seenFeatures = true
		data = data[padded:]
	}
	return qcowError("missing header extension terminator")
}

func (view *qcowView) span(start, length uint64) bool {
	return start <= uint64(view.fileSize) && length <= uint64(view.fileSize)-start
}

func (view *qcowView) addMetadata(offset uint64) error {
	if offset%view.cluster != 0 || !view.span(offset, view.cluster) {
		return qcowError("metadata extent is out of bounds or unaligned")
	}
	if _, exists := view.metadata[offset]; exists {
		return qcowError("overlapping metadata clusters")
	}
	view.metadata[offset] = struct{}{}
	return nil
}

func (view *qcowView) checkRefcount(offset uint64, exclusive bool) error {
	perBlock := view.cluster / 2
	index := offset / view.cluster
	blockIndex := index / perBlock
	if blockIndex >= uint64(len(view.refTable)/8) {
		return qcowError("referenced cluster outside the refcount table")
	}
	block := be.Uint64(view.refTable[blockIndex*8:])
	if block == 0 {
		return qcowError("missing refcount block for referenced cluster")
	}
	if view.refAt != block {
		if err := readAt(view.source, view.ref, int64(block)); err != nil {
			return err
		}
		view.refAt = block
	}
	count := be.Uint16(view.ref[index%perBlock*2:])
	if count == 0 || exclusive && count != 1 {
		return qcowError("invalid refcount for referenced cluster")
	}
	return nil
}

func (view *qcowView) entry(clusterIndex uint64) (uint64, error) {
	l2Count := view.cluster / 8
	l2Offset := be.Uint64(view.l1[clusterIndex/l2Count*8:]) & qcowOffsetMask
	if l2Offset == 0 {
		return 0, nil
	}
	if view.l2At != l2Offset {
		if err := readAt(view.source, view.l2, int64(l2Offset)); err != nil {
			return 0, err
		}
		view.l2At = l2Offset
	}
	return be.Uint64(view.l2[clusterIndex%l2Count*8:]), nil
}

func (view *qcowView) payload(entry uint64) (start, length uint64, err error) {
	if entry&qcowCompressed != 0 {
		if entry&qcowCopied != 0 {
			return 0, 0, qcowError("invalid compressed L2 flags")
		}
		shift := 62 - (view.clusterBits - 8)
		start = entry & ((uint64(1) << shift) - 1)
		length = ((entry>>shift&((uint64(1)<<(view.clusterBits-8))-1))+1)*512 - start%512
	} else {
		if entry & ^(qcowCopied|qcowOffsetMask|1) != 0 {
			return 0, 0, qcowError("invalid L2 flags")
		}
		start = entry & qcowOffsetMask
		if start == 0 {
			if entry&qcowCopied != 0 {
				return 0, 0, qcowError("copied flag on unallocated cluster")
			}
			return 0, 0, nil
		}
		if start%view.cluster != 0 {
			return 0, 0, qcowError("unaligned standard data cluster")
		}
		length = view.cluster
	}
	if start < view.cluster || length == 0 || !view.span(start, length) {
		return 0, 0, qcowError("data cluster out of bounds")
	}
	for pos := start &^ (view.cluster - 1); pos < start+length; pos += view.cluster {
		if _, exists := view.metadata[pos]; exists {
			return 0, 0, qcowError("payload overlaps metadata")
		}
		if err := view.checkRefcount(pos, entry&qcowCopied != 0); err != nil {
			return 0, 0, err
		}
	}
	return start, length, nil
}

func (view *qcowView) readCluster(output []byte, index, within uint64) error {
	entry, err := view.entry(index)
	if err != nil {
		return err
	}
	start, length, err := view.payload(entry)
	if err != nil {
		return err
	}
	if entry&qcowCompressed != 0 {
		if !view.dataValid || view.dataAt != index {
			view.dataValid = false
			encoded := make([]byte, length)
			if err := readAt(view.source, encoded, int64(start)); err != nil {
				return err
			}
			inflater := flate.NewReader(bytes.NewReader(encoded))
			defer inflater.Close()
			if _, err := io.ReadFull(inflater, view.data); err != nil {
				return qcowError("invalid zlib/DEFLATE cluster")
			}
			var extra [1]byte
			if count, err := inflater.Read(extra[:]); count != 0 || err != io.EOF {
				return qcowError("invalid DEFLATE end or excess decompressed data")
			}
			view.dataAt, view.dataValid = index, true
		}
		copy(output, view.data[within:])
		return nil
	}
	if start == 0 || entry&1 != 0 {
		clear(output)
		return nil
	}
	return readAt(view.source, output, int64(start+within))
}

func (view *qcowView) ReadAt(output []byte, offset int64) (int, error) {
	if offset < 0 || offset > view.size {
		return 0, io.EOF
	}
	view.mu.Lock()
	defer view.mu.Unlock()
	length := int(min(int64(len(output)), view.size-offset))
	for done := 0; done < length; {
		if err := view.ctx.Err(); err != nil {
			return done, err
		}
		position := uint64(offset) + uint64(done)
		within := position % view.cluster
		span := min(length-done, int(view.cluster-within))
		if err := view.readCluster(output[done:done+span], position/view.cluster, within); err != nil {
			return done, err
		}
		done += span
	}
	if length < len(output) {
		return length, io.EOF
	}
	return length, nil
}
