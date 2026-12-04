package datamount

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExportParentIsDerivedFromTwoCheckedComponents(t *testing.T) {
	request := ExportRequest{SystemID: "lab-desktop", Version: "v1", Role: "admin", Name: "first", DiskGUID: testCache,
		CachePARTUUID: testPartition, BaseSHA256: strings.Repeat("a", 64)}
	parent, err := exportParent(request)
	if err != nil || parent != `\CloudOS\Bases\lab-desktop\v1\base.vhdx` {
		t.Fatalf("parent %q, error %v", parent, err)
	}
	for _, value := range []string{`..`, `foo\bar`, `x:stream`, `lpt9`, `con`, `version.`, ``} {
		request.Version = value
		if _, err := exportParent(request); err == nil {
			t.Fatalf("accepted unsafe version %q", value)
		}
	}
}

func TestExportRejectsNonAdminAndUnsafeNames(t *testing.T) {
	request := ExportRequest{SystemID: "lab-desktop", Version: "v1", Role: "guest", Name: "first", DiskGUID: testCache,
		CachePARTUUID: testPartition, BaseSHA256: strings.Repeat("a", 64)}
	if _, err := exportParent(request); err == nil {
		t.Fatal("accepted non-admin export")
	}
	request.Role = "admin"
	for _, value := range []string{`..\new`, `file:stream`, `NUL`, `x.`, `\\.\PhysicalDrive9`, `E:raw`, ``} {
		request.Name = value
		if _, err := exportParent(request); err == nil {
			t.Fatalf("accepted unsafe name %q", value)
		}
	}
}

func TestExportCopiesExactSizeWithZerosAndNeverOverwrites(t *testing.T) {
	contents := []byte{1, 0, 0, 2, 3, 0}
	output := filepath.Join(t.TempDir(), "new.raw")
	result, err := copyRaw(t.Context(), output, int64(len(contents)), bytes.NewReader(contents), func() error { return nil })
	if err != nil || result.Bytes != int64(len(contents)) || result.SHA256 != "efd677555007c0376022a0306a0473cbe0022c3847adc76007cb71dbc5baa689" {
		t.Fatalf("unexpected result %+v, %v", result, err)
	}
	if _, err := copyRaw(t.Context(), output, 6, bytes.NewReader([]byte("change")), func() error { return nil }); !errors.Is(err, os.ErrExist) {
		t.Fatalf("existing destination not rejected: %v", err)
	}
	if actual, err := os.ReadFile(output); err != nil || !bytes.Equal(actual, contents) {
		t.Fatalf("unexpected contents %v, %v", actual, err)
	}
}

func TestExportRemovesIncompleteView(t *testing.T) {
	for name, input := range map[string]struct {
		reader  io.Reader
		recheck error
	}{
		"short read": {reader: bytes.NewReader([]byte("abc"))},
		"detached":   {reader: bytes.NewReader([]byte("abcd")), recheck: errors.New("attachment changed")},
	} {
		t.Run(name, func(t *testing.T) {
			output := filepath.Join(t.TempDir(), "new.raw")
			if _, err := copyRaw(t.Context(), output, 4, input.reader, func() error { return input.recheck }); err == nil {
				t.Fatal("incomplete view reported complete")
			}
			if _, err := os.Stat(output); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("partial view was left behind: %v", err)
			}
		})
	}
}
