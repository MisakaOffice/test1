package factorynative

import (
	"bytes"
	"testing"
)

func TestMigrationTemplateRequiresExactBytesAndStableMetadata(t *testing.T) {
	data := []byte("immutable template")
	image := sealedImage{File: sealedFile{Reference: 54, Size: int64(len(data)), Modified: 11, Changed: 22}, SHA256: sumBytes(data)}
	actual := image.File
	actual.Changed++
	if err := checkMigrationFile(t.Context(), blankName, image, actual, actual.Changed, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	for _, change := range []string{"base", "bytes", "acl", "file", "mtime", "renamed"} {
		candidate, name, before := actual, blankName, actual.Changed
		content := bytes.Clone(data)
		switch change {
		case "base":
			name = baseName
		case "bytes":
			content[0] ^= 1
		case "acl":
			candidate.Protection[0] ^= 1
		case "file":
			candidate.Reference++
		case "mtime":
			candidate.Modified++
		case "renamed":
			before++
		}
		if err := checkMigrationFile(t.Context(), name, image, candidate, before, bytes.NewReader(content)); err == nil {
			t.Fatalf("accepted %s change", change)
		}
	}
}
