package layerboot

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

const (
	ntfsMiB         = 1 << 20
	ntfsVolumeSize  = 6 << 30
	ntfsFirstLBA    = partitionLBA + volumeSectors
	ntfsHighCluster = 4112 * ntfsMiB
	ntfsQCOWCluster = 64 << 10
	ntfsLastLBA     = ntfsFirstLBA + ntfsVolumeSize/sectorSize + gptTableBlocks
	ntfsDiskSize    = (ntfsLastLBA + 1) * sectorSize
	ntfsFixtureFile = "template.bin.gz"
)

var ntfsNames = [...]string{baseline, "version.qcow2", "active.qcow2", "sparse.qcow2"}

type ntfsRun struct{ file, volume, size uint64 }
type ntfsSpan struct {
	offset uint64
	data   []byte
}
type ntfsLayout struct {
	runs  [len(ntfsNames)][]ntfsRun
	spans []ntfsSpan
}

func loadNTFSLayout(t *testing.T, path string) ntfsLayout {
	t.Helper()
	stream, err := gzip.NewReader(bytes.NewReader(readFixture(t, path, 2*ntfsMiB)))
	if err != nil {
		t.Fatalf("open NTFS template: %v", err)
	}
	defer stream.Close()
	data, err := io.ReadAll(io.LimitReader(stream, 33*ntfsMiB))
	if err != nil || len(data) >= 33*ntfsMiB {
		t.Fatalf("unpack bounded NTFS template: %v", err)
	}
	buffer := bytes.NewBuffer(data)
	read := func(size int) []byte {
		chunk := buffer.Next(size)
		if len(chunk) != size {
			t.Fatal("truncated NTFS template")
		}
		return chunk
	}
	number := func() uint64 { return binary.LittleEndian.Uint64(read(8)) }
	if string(read(8)) != "TCINTFS1" || number() != ntfsVolumeSize {
		t.Fatal("not a 6 GiB NTFS template")
	}
	var layout ntfsLayout
	var allocated []ntfsRun
	for index, size := range [...]uint64{4 * ntfsMiB, ntfsMiB, ntfsHighCluster + ntfsQCOWCluster, 2 * ntfsMiB} {
		flags, actualSize := uint64(0), number()
		if index == 3 {
			flags = 0x8000
		}
		if actualSize != size || number() != flags {
			t.Fatalf("wrong NTFS size or $DATA flags for %s", ntfsNames[index])
		}
		count := number()
		if count == 0 || count > 16 {
			t.Fatalf("unexpected run count %d for %s", count, ntfsNames[index])
		}
		var next uint64
		var hole bool
		for range count {
			run := ntfsRun{number(), number(), number()}
			if run.file != next || run.size == 0 || run.size > size-next || run.size%4096 != 0 {
				t.Fatalf("invalid file extent for %s: %+v", ntfsNames[index], run)
			}
			if run.volume == ^uint64(0) {
				if flags == 0 || run.file < ntfsMiB {
					t.Fatalf("unexpected NTFS hole for %s: %+v", ntfsNames[index], run)
				}
				hole = true
			} else {
				if run.volume%4096 != 0 || run.volume >= ntfsVolumeSize || run.size > ntfsVolumeSize-run.volume {
					t.Fatalf("invalid volume extent for %s: %+v", ntfsNames[index], run)
				}
				for _, other := range allocated {
					if run.volume < other.volume+other.size && other.volume < run.volume+run.size {
						t.Fatalf("overlapping NTFS allocation: %+v and %+v", run, other)
					}
				}
				allocated = append(allocated, run)
			}
			layout.runs[index] = append(layout.runs[index], run)
			next += run.size
		}
		if next != size || hole != (flags != 0) {
			t.Fatalf("incomplete NTFS runlist or missing sparse hole for %s", ntfsNames[index])
		}
	}
	var end uint64
	for {
		offset, size := number(), number()
		if offset == ntfsVolumeSize && size == 0 && buffer.Len() == 0 {
			break
		}
		if offset < end || offset >= ntfsVolumeSize || size == 0 || size > ntfsVolumeSize-offset ||
			offset%sectorSize != 0 || size%sectorSize != 0 || size > uint64(buffer.Len()) {
			t.Fatalf("invalid allocated template span: offset=%d size=%d", offset, size)
		}
		layout.spans = append(layout.spans, ntfsSpan{offset, read(int(size))})
		end = offset + size
	}
	boot := layout.sector(t, 0)
	backup := layout.sector(t, ntfsVolumeSize-sectorSize)
	if string(boot[3:11]) != "NTFS    " || binary.LittleEndian.Uint16(boot[11:]) != sectorSize || boot[13] != 8 ||
		binary.LittleEndian.Uint32(boot[28:]) != ntfsFirstLBA || binary.LittleEndian.Uint64(boot[40:]) != ntfsVolumeSize/sectorSize-1 ||
		!bytes.Equal(boot[510:], []byte{0x55, 0xaa}) || !bytes.Equal(boot, backup) {
		t.Fatal("invalid real NTFS geometry, boot signature, or backup boot sector")
	}
	return layout
}

func (layout ntfsLayout) sector(t *testing.T, offset uint64) []byte {
	t.Helper()
	for _, span := range layout.spans {
		if offset >= span.offset && offset+sectorSize <= span.offset+uint64(len(span.data)) {
			return span.data[offset-span.offset:][:sectorSize]
		}
	}
	t.Fatalf("NTFS template omitted sector at byte %d", offset)
	return nil
}

func ntfsFileSpans(t *testing.T, runs []ntfsRun, fileOffset uint64, data []byte) []ntfsSpan {
	t.Helper()
	var result []ntfsSpan
	for len(data) > 0 {
		index := slices.IndexFunc(runs, func(run ntfsRun) bool { return fileOffset >= run.file && fileOffset-run.file < run.size })
		if index < 0 || runs[index].volume == ^uint64(0) {
			t.Fatalf("qcow2 fixture write would leave allocated NTFS runs at file byte %d", fileOffset)
		}
		run := runs[index]
		inRun := fileOffset - run.file
		length := min(uint64(len(data)), run.size-inRun)
		result = append(result, ntfsSpan{run.volume + inRun, data[:length]})
		fileOffset += length
		data = data[length:]
	}
	return result
}

func ntfsOuterGPT(t *testing.T, esp []diskFile) []ntfsSpan {
	t.Helper()
	disk, err := makeProbeDisk(probePartition{espType, outerESP, esp})
	if err != nil {
		t.Fatal(err)
	}
	prefix := disk[:ntfsFirstLBA*sectorSize]
	entries := prefix[2*sectorSize : (2+gptTableBlocks)*sectorSize]
	data := entries[gptEntrySize:][:gptEntrySize]
	copy(data, dataType[:])
	copy(data[16:], outerVolume[:])
	binary.LittleEndian.PutUint64(data[32:], ntfsFirstLBA)
	binary.LittleEndian.PutUint64(data[40:], ntfsLastLBA-gptTableBlocks-1)
	binary.LittleEndian.PutUint32(prefix[458:], ntfsLastLBA)
	primary := prefix[sectorSize:][:sectorSize]
	backup := append([]byte(nil), primary...)
	for _, header := range []struct {
		data                []byte
		self, peer, entries uint64
	}{
		{primary, 1, ntfsLastLBA, 2},
		{backup, ntfsLastLBA, 1, ntfsLastLBA - gptTableBlocks},
	} {
		clear(header.data[16:20])
		binary.LittleEndian.PutUint64(header.data[24:], header.self)
		binary.LittleEndian.PutUint64(header.data[32:], header.peer)
		binary.LittleEndian.PutUint64(header.data[48:], ntfsLastLBA-gptTableBlocks-1)
		binary.LittleEndian.PutUint64(header.data[72:], header.entries)
		binary.LittleEndian.PutUint32(header.data[88:], crc32.ChecksumIEEE(entries))
		binary.LittleEndian.PutUint32(header.data[16:], crc32.ChecksumIEEE(header.data[:92]))
	}
	return []ntfsSpan{
		{0, prefix},
		{(ntfsLastLBA - gptTableBlocks) * sectorSize, entries},
		{ntfsLastLBA * sectorSize, backup},
	}
}

func addNTFSOffset(spans []ntfsSpan) []ntfsSpan {
	shifted := make([]ntfsSpan, len(spans))
	for index, span := range spans {
		shifted[index] = ntfsSpan{ntfsFirstLBA*sectorSize + span.offset, span.data}
	}
	return shifted
}

func writeNTFSOuter(t *testing.T, dir string, tools map[string]string, spans []ntfsSpan) {
	t.Helper()
	raw, err := os.OpenFile(filepath.Join(dir, "outer.raw"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if err := markNTFSTestSparse(raw); err != nil {
		t.Fatal(err)
	}
	if err := raw.Truncate(int64(ntfsDiskSize)); err != nil {
		t.Fatal(err)
	}
	for _, span := range spans {
		if span.offset%sectorSize != 0 || len(span.data)%sectorSize != 0 || span.offset >= ntfsDiskSize || uint64(len(span.data)) > ntfsDiskSize-span.offset {
			t.Fatalf("out-of-bounds or unaligned outer qcow2 write: byte %d length %d", span.offset, len(span.data))
		}
		if count, err := raw.WriteAt(span.data, int64(span.offset)); err != nil || count != len(span.data) {
			t.Fatalf("short binary write to sparse fixture: %d/%d: %v", count, len(span.data), err)
		}
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	command(t, dir, tools["qemu-img"], "convert", "-f", "raw", "-O", "qcow2", "outer.raw", "outer.qcow2")
	if chain := (qcowFixture{dir: dir, img: tools["qemu-img"]}).chain(t, "outer.qcow2"); len(chain) != 1 {
		t.Fatal("outer NTFS drive must not have a backing file")
	}
	want := spans[0].data
	command(t, dir, tools["qemu-img"], "dd", "-f", "qcow2", "-O", "raw", "bs=512", fmt.Sprintf("count=%d", len(want)/512), "if=outer.qcow2", "of=esp-readback.bin")
	if !bytes.Equal(readFixture(t, filepath.Join(dir, "esp-readback.bin"), int64(len(want))), want) {
		t.Fatal("outer qcow2 does not contain the complete intended ESP")
	}
}
