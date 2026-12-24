package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPackInspectOnlyAndNoOverwrite(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"kernel", "initrd", "root.ext4"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	archive := filepath.Join(dir, "ubuntu.cloudos.qcow2")
	args := []string{"pack", "-v0", dir, "-system", "ubuntu", "-lineage", strings.Repeat("a", 32), "-out", archive}
	ctx := context.Background()
	var printed bytes.Buffer
	if err := run(ctx, args, &printed); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, args, &printed); err == nil {
		t.Fatal("replaced existing package")
	}
	printed.Reset()
	if err := run(ctx, []string{"inspect", "-verify", archive}, &printed); err != nil || !strings.Contains(printed.String(), `"verified": true`) {
		t.Fatal(printed.String(), err)
	}
	if err := run(ctx, []string{"deploy", archive}, &printed); err == nil {
		t.Fatal("deployment verb accepted")
	}
}
