package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestImportMediaRejectsInvalidArguments(t *testing.T) {
	ctx := context.Background()
	consume := func(*os.File) error { return nil }
	for _, id := range []string{"", "-usb", ".usb", "/dev/sdb1", "8:17", strings.Repeat("a", 129)} {
		if _, err := BrowseImportMedia(ctx, id, ""); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("browse ID %q: %v", id, err)
		}
		if err := WithImportMediaFile(ctx, id, "disk.qcow2", consume); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("open ID %q: %v", id, err)
		}
	}
	for _, relative := range []string{".", "../outside", "/absolute", "double//slash", "safe/../disk.qcow2", "trailing/", "a\\b", "C:abc", "a\x00b", "a\nb", "a\xffb", strings.Repeat("a", 4096)} {
		if _, err := BrowseImportMedia(ctx, "usb-1.A_b", relative); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("browse path %.80q: %v", relative, err)
		}
	}
	for _, relative := range []string{"", "folder", "folder/disk.iso", "../disk.qcow2", "a\\disk.qcow2"} {
		if err := WithImportMediaFile(ctx, "usb-1", relative, consume); !errors.Is(err, ErrInvalidArgument) {
			t.Errorf("open path %q: %v", relative, err)
		}
	}
	if err := WithImportMediaFile(ctx, "usb-1", "镜像 目录/Windows.QCOW2", nil); !errors.Is(err, ErrInvalidArgument) {
		t.Errorf("nil consumer: %v", err)
	}
}

func TestImportMediaListingFiltersAndSortsOneDirectory(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"z 目录", "a 目录"} {
		if err := os.Mkdir(filepath.Join(root, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"镜像 2.qCoW2", "A.QCOW", "skip.iso", filepath.Join("a 目录", "nested.qcow2")} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("disk"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	directory, err := os.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer directory.Close()
	listing, err := readImportMediaListing(context.Background(), "卷内 目录", directory.Readdirnames, func(name string) (os.FileInfo, error) {
		return os.Lstat(filepath.Join(root, name))
	})
	want := ImportMediaListing{Entries: []ImportMediaEntry{
		{Name: "a 目录", Path: "卷内 目录/a 目录", Kind: "directory"},
		{Name: "z 目录", Path: "卷内 目录/z 目录", Kind: "directory"},
		{Name: "A.QCOW", Path: "卷内 目录/A.QCOW", Kind: "image", SizeBytes: 4},
		{Name: "镜像 2.qCoW2", Path: "卷内 目录/镜像 2.qCoW2", Kind: "image", SizeBytes: 4},
	}}
	if err != nil || !reflect.DeepEqual(listing, want) {
		t.Fatalf("listing = %+v, %v; want %+v", listing, err, want)
	}
}

func TestImportMediaListingBoundsEntriesAndScannedNames(t *testing.T) {
	file := filepath.Join(t.TempDir(), "disk.qcow2")
	if err := os.WriteFile(file, []byte("disk"), 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name       string
		extension  string
		total      int
		wantCount  int
		wantVisits int
		truncated  bool
	}{
		{"entry limit", ".qcow2", importMediaMaxEntries + 1, importMediaMaxEntries, importMediaMaxEntries + 1, true},
		{"exact entry limit", ".qcow2", importMediaMaxEntries, importMediaMaxEntries, importMediaMaxEntries, false},
		{"scan limit", ".txt", importMediaMaxScanned + 100, 0, importMediaMaxScanned, true},
		{"exact scan limit", ".txt", importMediaMaxScanned, 0, importMediaMaxScanned, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			seen, inspected := 0, 0
			listing, err := readImportMediaListing(context.Background(), "", func(count int) ([]string, error) {
				if count < 1 || count > 64 {
					t.Fatalf("unbounded directory read: %d", count)
				}
				if seen == test.total {
					return nil, io.EOF
				}
				names := make([]string, 0, count)
				for len(names) < count && seen < test.total {
					names = append(names, fmt.Sprintf("%06d%s", test.total-seen, test.extension))
					seen++
				}
				return names, nil
			}, func(string) (os.FileInfo, error) {
				inspected++
				return info, nil
			})
			if err != nil || listing.Truncated != test.truncated || len(listing.Entries) != test.wantCount || inspected != test.wantVisits {
				t.Fatalf("count = %d, truncated = %t, inspected = %d, error = %v", len(listing.Entries), listing.Truncated, inspected, err)
			}
			for index := 1; index < len(listing.Entries); index++ {
				if listing.Entries[index-1].Name > listing.Entries[index].Name {
					t.Fatal("entries are not sorted")
				}
			}
		})
	}
}

func TestImportMediaListingEmptyJSON(t *testing.T) {
	listing, err := readImportMediaListing(context.Background(), "", func(int) ([]string, error) { return nil, io.EOF }, nil)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(listing)
	if err != nil || string(encoded) != `{"entries":[],"truncated":false}` {
		t.Fatalf("JSON = %s, %v", encoded, err)
	}
}
