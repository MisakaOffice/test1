package runtime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"clouddesktop/cloudos/core/internal/vhdx"
)

func TestVerifyVHDXUsesVHDXInspector(t *testing.T) {
	path := filepath.Join(t.TempDir(), "image.vhdx")
	if err := os.WriteFile(path, []byte("not vhdx"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := VerifyVHDX(context.Background(), path)
	if err == nil {
		t.Fatal("VerifyVHDX() error = nil")
	}
	var runtimeErr *Error
	if !errors.As(err, &runtimeErr) {
		t.Fatalf("error = %T %v, want *Error", err, err)
	}
	if _, vhdxErr := vhdx.Inspect(path); vhdxErr == nil {
		t.Fatal("fixture unexpectedly valid")
	}
}
