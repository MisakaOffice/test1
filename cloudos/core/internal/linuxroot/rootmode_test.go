package linuxroot

import (
	"io/fs"
	"testing"
)

func TestUpperPreservesSearchablePublishedRootMode(t *testing.T) {
	for _, mode := range []fs.FileMode{0755, 0555, 0711} {
		got, err := rootPermissions(mode)
		if err != nil || got != mode {
			t.Fatalf("%o: %o, %v", mode, got, err)
		}
	}
	for _, mode := range []fs.FileMode{0700, 0750, 0777, 0775} {
		if _, err := rootPermissions(mode); err == nil {
			t.Fatalf("unsafe or inaccessible root accepted: %o", mode)
		}
	}
}
