package lanservice

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"clouddesktop/cloudos/core/internal/distchunk"
)

type noImageReads struct{}

func (noImageReads) ReadAt([]byte, int64) (int, error) { return 0, errors.New("unexpected disk read") }

func TestCachedIndexDetectsCorruptBlockMap(t *testing.T) {
	dir := t.TempDir()
	data := bytes.Repeat([]byte("local fixture data"), 10000)
	digest := distchunk.Sum(data).String()
	src := distchunk.SectionSource{Name: distchunk.V1, Size: int64(len(data)), Reader: bytes.NewReader(data)}
	first, err := cachedSection(context.Background(), dir, digest, src)
	if err != nil {
		t.Fatal(err)
	}
	src.Reader = noImageReads{}
	cached, err := cachedSection(context.Background(), dir, digest, src)
	if err != nil || cached.Digest != first.Digest || cached.Name != distchunk.V1 {
		t.Fatalf("cache did not avoid disk reads: %v", err)
	}
	path := filepath.Join(dir, digest+".index")
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	var saved sectionIndex
	blob, err := io.ReadAll(file)
	_ = file.Close()
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(blob, &saved); err != nil {
		t.Fatal(err)
	}
	saved.Manifest.Sections[0].Chunks[0].Hash = distchunk.Sum([]byte("changed"))
	if err = os.WriteFile(path, pack(saved), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = cachedSection(context.Background(), dir, digest, src); err == nil {
		t.Fatal("accepted corrupt index without re-reading the source")
	}
}
