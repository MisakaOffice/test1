package distchunk

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
)

const ChunkerAlgorithm = "cdc-zero-runs-v2"

const zeroAlignment = 4 << 10

var gearTable = func() [256]uint64 {
	var table [256]uint64
	var seed uint64 = 0x43a676e8ecfe172a
	for index := range table {
		seed += 0x9e3779b97f4a7c15
		value := seed
		value = (value ^ (value >> 30)) * 0xbf58476d1ce4e5b9
		value = (value ^ (value >> 27)) * 0x94d049bb133111eb
		table[index] = value ^ (value >> 31)
	}
	return table
}()

func scanSection(ctx context.Context, source SectionSource) (Section, error) {
	section := Section{Name: source.Name, Size: source.Size}
	reader := io.NewSectionReader(source.Reader, 0, source.Size)
	digest := sha256.New()
	chunkBuf := make([]byte, MaxChunkSize)
	readBuf := make([]byte, 128<<10)
	var zeros [zeroAlignment]byte
	zeroDigests := make(map[int64]Hash)
	var rolling uint64
	var length int
	var nonzero byte
	var offset int64
	var zeroRun int64
	emit := func(size int64, hash Hash, zero bool) {
		section.Chunks = append(section.Chunks, Chunk{
			Block: Block{Hash: hash, Length: size}, Offset: offset, Zero: zero,
		})
		offset += size
	}
	flush := func() {
		emit(int64(length), Sum(chunkBuf[:length]), nonzero == 0)
		length, rolling, nonzero = 0, 0, 0
	}
	feed := func(data []byte) {
		for _, value := range data {
			rolling = (rolling << 1) + gearTable[value]
			chunkBuf[length] = value
			length++
			nonzero |= value
			if length >= MinChunkSize && (length == MaxChunkSize ||
				(length < TargetChunkSize && rolling&(2*TargetChunkSize-1) == 0) ||
				(length >= TargetChunkSize && rolling&(TargetChunkSize/2-1) == 0)) {
				flush()
			}
		}
	}
	feedZeros := func(count int64) {
		for count > 0 {
			span := min(count, int64(len(zeros)))
			feed(zeros[:span])
			count -= span
		}
	}
	flushZeros := func(final bool) error {
		var padding int64
		if length > 0 && length < MinChunkSize {
			padding = int64((MinChunkSize - length + zeroAlignment - 1) &^ (zeroAlignment - 1))
		}
		if zeroRun < padding+MinChunkSize && !(final && length == 0 && zeroRun > 0) {
			feedZeros(zeroRun)
			zeroRun = 0
			return nil
		}
		clear(chunkBuf[length : length+int(padding)])
		length += int(padding)
		zeroRun -= padding
		if length != 0 {
			flush()
		}
		for zeroRun > 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
			span := min(zeroRun, int64(MaxChunkSize))
			if tail := zeroRun - span; !final && tail > 0 && tail < MinChunkSize {
				span -= MinChunkSize - tail
			}
			hash, ok := zeroDigests[span]
			if !ok {
				zeroHash := sha256.New()
				for left := span; left > 0; {
					count := min(left, int64(len(zeros)))
					_, _ = zeroHash.Write(zeros[:count])
					left -= count
				}
				hash = Hash(zeroHash.Sum(nil))
				if span%zeroAlignment == 0 {
					zeroDigests[span] = hash
				}
			}
			emit(span, hash, true)
			zeroRun -= span
		}
		return nil
	}
	for remaining := source.Size; remaining > 0; {
		if err := ctx.Err(); err != nil {
			return Section{}, err
		}
		count := min(remaining, int64(len(readBuf)))
		data := readBuf[:count]
		if _, err := io.ReadFull(reader, data); err != nil {
			return Section{}, err
		}
		remaining -= count
		_, _ = digest.Write(data)
		for len(data) > 0 {
			span := min(len(data), len(zeros))
			quantum := data[:span]
			data = data[span:]
			if bytes.Equal(quantum, zeros[:span]) {
				zeroRun += int64(span)
				continue
			}
			if err := flushZeros(false); err != nil {
				return Section{}, err
			}
			feed(quantum)
		}
	}
	if err := flushZeros(true); err != nil {
		return Section{}, err
	}
	if length > 0 {
		flush()
	}
	section.Digest = Hash(digest.Sum(nil))
	return section, ctx.Err()
}

type FetchFunc func(context.Context, Hash) (io.ReadCloser, error)

type sourceChunk struct {
	chunk  Chunk
	reader io.ReaderAt
}

type Source struct {
	chunks map[Hash]sourceChunk
}

func NewSource(manifest Manifest, trustedRoot Hash, sources ...SectionSource) (*Source, error) {
	if err := manifest.Verify(trustedRoot); err != nil {
		return nil, err
	}
	byName := make(map[SectionName]SectionSource, len(sources))
	for _, source := range sources {
		if source.Reader == nil || byName[source.Name].Reader != nil {
			return nil, fmt.Errorf("invalid source reader for %s", source.Name)
		}
		byName[source.Name] = source
	}
	result := &Source{chunks: make(map[Hash]sourceChunk)}
	for _, section := range manifest.Sections {
		source, ok := byName[section.Name]
		if !ok {
			continue
		}
		delete(byName, section.Name)
		if source.Size != section.Size {
			return nil, fmt.Errorf("source reader size does not match %s", section.Name)
		}
		for _, chunk := range section.Chunks {
			if _, exists := result.chunks[chunk.Hash]; !exists {
				result.chunks[chunk.Hash] = sourceChunk{chunk: chunk, reader: source.Reader}
			}
		}
	}
	if len(sources) == 0 || len(byName) != 0 {
		return nil, errors.New("source sections do not match manifest")
	}
	return result, nil
}

func (source *Source) ReadChunk(ctx context.Context, hash Hash) (io.ReadCloser, error) {
	entry, ok := source.chunks[hash]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrChunkUnavailable, hash)
	}
	data, err := readBlock(ctx, io.NewSectionReader(entry.reader, entry.chunk.Offset, entry.chunk.Length), entry.chunk.Block)
	if err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

func readBlock(ctx context.Context, reader io.Reader, block Block) ([]byte, error) {
	data := make([]byte, block.Length)
	digest := sha256.New()
	verified := io.TeeReader(reader, digest)
	for offset := 0; offset < len(data); {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		end := min(offset+128<<10, len(data))
		if _, err := io.ReadFull(verified, data[offset:end]); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return nil, fmt.Errorf("%w: short block %s", ErrIntegrity, block.Hash)
			}
			return nil, err
		}
		offset = end
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var extra [1]byte
	if _, err := io.ReadFull(reader, extra[:]); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("%w: overlong block %s", ErrIntegrity, block.Hash)
		}
		return nil, err
	}
	if Hash(digest.Sum(nil)) != block.Hash {
		return nil, fmt.Errorf("%w: SHA-256 mismatch for %s", ErrIntegrity, block.Hash)
	}
	return data, ctx.Err()
}
