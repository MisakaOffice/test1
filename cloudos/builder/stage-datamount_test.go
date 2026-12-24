package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestStageOnlyVerifiedDataMount(t *testing.T) {
	bundle := t.TempDir()
	root := t.TempDir()
	program := []byte("wrong program")
	manual := []byte("personal disk service")
	write := func(name string, data []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(bundle, name), data, 0644); err != nil {
			t.Fatal(err)
		}
	}
	write("cloudos-datamount.exe", program)
	write("datamount.md", manual)
	write("guestool-windows.exe", []byte("not for the ISO"))
	if err := stageDataMount("", bundle, root); err == nil {
		t.Fatal("accepted missing checksums")
	}
	sums := []byte(fmt.Sprintf("%x  cloudos-datamount.exe\n%x  datamount.md\n", sha256.Sum256(program), sha256.Sum256(manual)))
	write("SHA256SUMS", sums)
	if err := stageDataMount("", bundle, root); err == nil {
		t.Fatal("accepted invalid executable with matching hashes")
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatal("failed preflight changed payload", err)
	}
	write("datamount.md", []byte("changed"))
	if _, err := verifiedFile(bundle, "datamount.md", sums); err == nil {
		t.Fatal("accepted modified documentation")
	}
	write("datamount.md", manual)
	if _, err := verifiedFile(bundle, "datamount.md", append(sums, sums...)); err == nil {
		t.Fatal("accepted ambiguous checksum")
	}
}
