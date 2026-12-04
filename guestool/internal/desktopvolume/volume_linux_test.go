package desktopvolume

import (
	"context"
	"crypto/sha256"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestProbeNTFSOnRegularFileFixture(t *testing.T) {
	for _, path := range []string{"/usr/sbin/mkntfs", "/usr/bin/ntfs-3g.probe", "/usr/bin/ntfsinfo", "/usr/bin/ntfsls", "/usr/bin/ntfscat"} {
		if _, err := os.Stat(path); os.IsNotExist(err) {
			t.Skipf("fixture requires %s", path)
		}
	}
	path := filepath.Join(t.TempDir(), "regular-file.ntfs")
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal(err)
	}
	const size = 64 << 20
	if err := file.Truncate(size); err != nil {
		file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	command := exec.CommandContext(t.Context(), "/usr/sbin/mkntfs", "--force", "--quick", "--sector-size", "512", path)
	if data, err := command.CombinedOutput(); err != nil {
		t.Fatalf("fixture initialization: %v %s", err, data)
	}
	fixture, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer fixture.Close()
	if _, err := readNTFS(fixture, size, 512); err != nil {
		t.Fatal(err)
	}
	digest := func() string {
		hash := sha256.New()
		if _, err := io.Copy(hash, io.NewSectionReader(fixture, 0, size)); err != nil {
			t.Fatal(err)
		}
		return string(hash.Sum(nil))
	}
	before := digest()
	for range 2 {
		if err := probeNTFS(context.Background(), fixture); err != nil {
			t.Fatal(err)
		}
	}
	if after := digest(); before != after {
		t.Fatal("read-only NTFS probes changed the fixture")
	}
}
