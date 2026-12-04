package runtime

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestNamedImportCannotReplaceLayerBase(t *testing.T) {
	systems := t.TempDir()
	source := filepath.Join(t.TempDir(), "source.qcow2")
	base := importMediaStoreFixture(3)
	if err := os.WriteFile(source, base, 0600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(installImageCommandRunner(importMediaStoreRunnerFunc(func(_ context.Context, _ string, _ ...string) ([]byte, error) {
		return []byte(healthyImportMediaCheck), nil
	})))
	request := ImportSystemRequest{SourceQCOW2: source, SystemID: "demo", SystemsDir: systems, SetCurrent: true}
	record, err := ImportQCOW2System(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	repeated, err := ImportQCOW2System(t.Context(), request)
	if err != nil || repeated != record {
		t.Errorf("identical import changed the registered base: %+v, %v", repeated, err)
	}
	updated := bytes.Clone(base)
	updated[len(updated)-1] ^= 1
	if err := os.WriteFile(source, updated, 0600); err != nil {
		t.Fatal(err)
	}
	_, err = ImportQCOW2System(t.Context(), request)
	var conflict *Error
	if !errors.As(err, &conflict) || conflict.Code != "system-conflict" {
		t.Errorf("different image with existing system ID: %v", err)
	}
	if disk, err := os.ReadFile(record.ImagePath); err != nil || !bytes.Equal(disk, base) {
		t.Fatalf("registered base changed: %v", err)
	}
	assertImportMediaStoreEntries(t, systems, "current-system", "demo")
}
