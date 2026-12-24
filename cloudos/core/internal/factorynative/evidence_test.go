package factorynative

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestOperatorSuppliedRestartAreas(t *testing.T) {
	paths := os.Getenv("FACTORY_TEST_RESTART_SAMPLES")
	if paths == "" {
		t.Skip("no external, offline restart area samples supplied")
	}
	for _, item := range filepath.SplitList(paths) {
		path, sizeText, found := strings.Cut(item, "|")
		t.Run(filepath.Base(path), func(t *testing.T) {
			size, err := strconv.ParseUint(sizeText, 10, 64)
			if !found || err != nil {
				t.Fatal("expected PATH|FULL_LOG_BYTES")
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := checkJournal(journalRead{prefix: data, size: size}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
