package assistance

import (
	"path/filepath"
	"testing"
)

func TestLocalToolOnly(t *testing.T) {
	if !filepath.IsAbs(tool()) || Guidance() == "" {
		t.Fatal("trusted local helper and user guidance required")
	}
	if !Available() && Launch() == nil {
		t.Fatal("reported missing application as launched")
	}
}
