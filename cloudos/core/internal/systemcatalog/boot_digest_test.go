package systemcatalog

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
)

type cancellingBootReader struct {
	*bytes.Reader
	cancel context.CancelFunc
	reads  int
}

func (reader *cancellingBootReader) ReadAt(dst []byte, offset int64) (int, error) {
	reader.reads++
	if reader.reads == 2 {
		reader.cancel()
	}
	return reader.Reader.ReadAt(dst, offset)
}

func TestBootDigest(t *testing.T) {
	data := bytes.Repeat([]byte("VHDX-test-0123456789"), 300000)
	buffer := make([]byte, 2<<20)
	for _, length := range []int{1, 1 << 20, 2 << 20, len(data) - 3} {
		got, err := bootDigest(t.Context(), bytes.NewReader(data), int64(length), buffer)
		if err != nil || got != fmt.Sprintf("%x", sha256.Sum256(data[:length])) {
			t.Fatalf("length=%d hash=%s err=%v", length, got, err)
		}
	}
	if _, err := bootDigest(t.Context(), bytes.NewReader(data), int64(len(data)+1), buffer); !errors.Is(err, io.EOF) {
		t.Fatalf("truncated read: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	reader := &cancellingBootReader{Reader: bytes.NewReader(data), cancel: cancel}
	if _, err := bootDigest(ctx, reader, int64(len(data)), buffer); !errors.Is(err, context.Canceled) || reader.reads != 2 {
		t.Fatalf("cancelled after %d reads: %v", reader.reads, err)
	}
}

func TestVerifiedBootRejectsChangedParentTail(t *testing.T) {
	catalog := separateCatalog(t)
	parent := bytes.Repeat([]byte("base"), 900001)
	id := enrollInstance(t, catalog, map[Role]string{RoleV0: string(parent), RoleActive: "leaf", RoleBootConfig: "boot"})
	path := filepath.Join(reserveReturnInstance(t, catalog, id), "v0.img")
	before := signedCatalogBytes(t, catalog)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	parent[len(parent)-1] ^= 1
	if err := os.WriteFile(path, parent, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	token, err := catalog.BeginVerifiedInstanceBoot(id, rejectBootCallback(t))
	if token != "" || !errors.Is(err, ErrOwnership) || !bytes.Equal(before, signedCatalogBytes(t, catalog)) {
		t.Fatalf("modified parent: token=%q err=%v", token, err)
	}
}

func BenchmarkBootDigest(bench *testing.B) {
	const size = 128 << 20
	file, err := os.CreateTemp(bench.TempDir(), "parent")
	if err != nil {
		bench.Fatal(err)
	}
	defer file.Close()
	block := bytes.Repeat([]byte("base"), 1<<18)
	for offset := 0; offset < size; offset += len(block) {
		if _, err := file.Write(block); err != nil {
			bench.Fatal(err)
		}
	}
	for _, variant := range []string{"serial", "pipeline"} {
		bench.Run(variant, func(bench *testing.B) {
			buffer := make([]byte, 2<<20)
			bench.SetBytes(size)
			for bench.Loop() {
				if variant == "pipeline" {
					if _, err := bootDigest(bench.Context(), file, size, buffer); err != nil {
						bench.Fatal(err)
					}
					continue
				}
				hash := sha256.New()
				for offset := 0; offset < size; offset += len(block) {
					if _, err := file.ReadAt(block, int64(offset)); err != nil {
						bench.Fatal(err)
					}
					hash.Write(block)
				}
				hash.Sum(nil)
			}
		})
	}
}
