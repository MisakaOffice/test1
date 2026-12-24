package desktopvolume

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"math/rand"
	"testing"
)

type compressedSize int64

func (size *compressedSize) Write(data []byte) (int, error) {
	*size += compressedSize(len(data))
	return len(data), nil
}

func BenchmarkSnapshotGzip(b *testing.B) {
	const size = 32 << 20
	zeros := make([]byte, size)
	mixed := make([]byte, size)
	random := rand.New(rand.NewSource(15))
	pattern := make([]byte, 4<<10)
	_, _ = random.Read(pattern)
	for offset := 0; offset < len(mixed); offset += 4 << 20 {
		_, _ = random.Read(mixed[offset : offset+1<<20])
		for block := offset + 1<<20; block < offset+2<<20; block += len(pattern) {
			copy(mixed[block:], pattern)
		}
	}
	for _, fixture := range []struct {
		name string
		data []byte
	}{{"zeros", zeros}, {"mixed", mixed}} {
		for _, level := range []struct {
			name  string
			value int
		}{{"default", gzip.DefaultCompression}, {"fast", gzip.BestSpeed}} {
			b.Run(fixture.name+"/"+level.name, func(b *testing.B) {
				var written compressedSize
				b.SetBytes(size)
				for b.Loop() {
					buffer := bufio.NewWriterSize(&written, 256<<10)
					writer, err := gzip.NewWriterLevel(buffer, level.value)
					if err != nil {
						b.Fatal(err)
					}
					if _, err := copyBounded(b.Context(), writer, bytes.NewReader(fixture.data), size); err != nil {
						b.Fatal(err)
					}
					if err := writer.Close(); err != nil {
						b.Fatal(err)
					}
					if err := buffer.Flush(); err != nil {
						b.Fatal(err)
					}
				}
				b.ReportMetric(float64(written)/float64(b.N), "compressed-B/op")
			})
		}
	}
}
