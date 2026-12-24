package winpackage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestInspectRejectsFIFO(t *testing.T) {
	root, _ := testPackage(t, []byte(testINF), testDriver())
	path := filepath.Join(root, catName)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	report, err := Inspect(context.Background(), root)
	if err != nil || report.Status != StatusInvalid || report.StructureValid || report.SignatureVerified {
		t.Fatalf("Inspect FIFO = %+v, %v", report, err)
	}
}

func TestInspectReportsPermissionError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("read restrictions do not apply to root")
	}
	root, _ := testPackage(t, []byte(testINF), testDriver())
	if err := os.Chmod(filepath.Join(root, sysName), 0); err != nil {
		t.Fatal(err)
	}
	report, err := Inspect(context.Background(), root)
	if !errors.Is(err, os.ErrPermission) || report.Status != StatusInspectionError || report.SignatureVerified {
		t.Fatalf("Inspect unreadable SYS = %+v, %v", report, err)
	}
}
