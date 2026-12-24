package nativevhd

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"clouddesktop/cloudos/core/internal/vhdx"
)

func TestRealQEMUConvertsConfinedRelativeChainAndImportsFixed(t *testing.T) {
	if _, err := exec.LookPath("qemu-img"); err != nil {
		t.Skip("qemu-img not installed")
	}
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "parents"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "disk.raw"), bytes.Repeat([]byte{0x73}, 3*vhdx.MiB+512), 0o600); err != nil {
		t.Fatal(err)
	}
	runQEMUFixture(t, dir, "convert", "-f", "raw", "-O", "qcow2", "disk.raw", "first.qcow2")
	runQEMUFixture(t, filepath.Join(dir, "parents"), "create", "-f", "qcow2", "-F", "qcow2", "-b", "../first.qcow2", "second.qcow2")
	runQEMUFixture(t, dir, "create", "-f", "qcow2", "-F", "qcow2", "-b", "parents/second.qcow2", "third.qcow2")
	manager := Manager{Root: t.TempDir(), ReserveBytes: 1}
	selection := Selection{SystemID: "lab", Version: "third", Role: "user"}
	state, err := manager.Prepare(t.Context(), selection, filepath.Join(dir, "third.qcow2"))
	if err != nil {
		t.Fatal(err)
	}
	if !state.Verified || filepath.Base(state.BasePath) != "base-"+selection.BaseKey()+".vhdx" || filepath.Dir(state.BasePath) != filepath.Dir(state.ActivePath) || state.VirtualSize != 3*vhdx.MiB+512 {
		t.Fatalf("unexpected converted cache state: %+v", state)
	}
	runQEMUFixture(t, dir, "check", "-f", "vhdx", state.BasePath)
	runQEMUFixture(t, dir, "compare", "-f", "vhdx", "-F", "raw", state.BasePath, "disk.raw")
	reimport := Manager{Root: t.TempDir(), ReserveBytes: 1}
	if imported, err := reimport.Prepare(t.Context(), selection, state.BasePath); err != nil || imported.BaseSHA256 != state.BaseSHA256 {
		t.Fatalf("reimport did not preserve fixed-image bytes: %+v, %v", imported, err)
	}
}

func TestQCOWRejectsAbsoluteEscapedSymlinkAndExternalReferences(t *testing.T) {
	if _, err := exec.LookPath("qemu-img"); err != nil {
		t.Skip("qemu-img not installed")
	}
	dir := t.TempDir()
	sources := filepath.Join(dir, "source")
	if err := os.Mkdir(sources, 0o700); err != nil {
		t.Fatal(err)
	}
	runQEMUFixture(t, dir, "create", "-f", "qcow2", "parent.qcow2", "1M")
	tests := []struct{ name, backing, want string }{
		{"escape", "../parent.qcow2", "escapes"},
		{"absolute", filepath.Join(dir, "parent.qcow2"), "confined relative"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			runQEMUFixture(t, sources, "create", "-f", "qcow2", "-F", "qcow2", "-b", test.backing, test.name+".qcow2")
			assertSourceRejected(t, filepath.Join(sources, test.name+".qcow2"), test.want)
		})
	}
	t.Run("external data file", func(t *testing.T) {
		runQEMUFixture(t, sources, "create", "-f", "qcow2", "-o", "data_file=external.raw", "external.qcow2", "1M")
		assertSourceRejected(t, filepath.Join(sources, "external.qcow2"), "external data")
	})
	t.Run("protocol backing name", func(t *testing.T) {
		runQEMUFixture(t, sources, "create", "-f", "qcow2", "-F", "qcow2", "-u", "-b", "file:outside.qcow2", "protocol.qcow2", "1M")
		assertSourceRejected(t, filepath.Join(sources, "protocol.qcow2"), "confined relative")
	})
	t.Run("cycle", func(t *testing.T) {
		runQEMUFixture(t, sources, "create", "-f", "qcow2", "-F", "qcow2", "-u", "-b", "other.qcow2", "cycle.qcow2", "1M")
		runQEMUFixture(t, sources, "create", "-f", "qcow2", "-F", "qcow2", "-u", "-b", "cycle.qcow2", "other.qcow2", "1M")
		assertSourceRejected(t, filepath.Join(sources, "cycle.qcow2"), "cycle in QCOW2")
	})
	t.Run("hard link", func(t *testing.T) {
		if err := os.Link(filepath.Join(dir, "parent.qcow2"), filepath.Join(sources, "hard.qcow2")); err != nil {
			t.Skipf("cannot create hard link: %v", err)
		}
		runQEMUFixture(t, sources, "create", "-f", "qcow2", "-F", "qcow2", "-b", "hard.qcow2", "hard-overlay.qcow2")
		assertSourceRejected(t, filepath.Join(sources, "hard-overlay.qcow2"), "hard links")
	})
	t.Run("symlink backing file", func(t *testing.T) {
		if err := os.Symlink(filepath.Join(dir, "parent.qcow2"), filepath.Join(sources, "link.qcow2")); err != nil {
			t.Skipf("cannot create symlink: %v", err)
		}
		runQEMUFixture(t, sources, "create", "-f", "qcow2", "-F", "qcow2", "-b", "link.qcow2", "link-overlay.qcow2")
		assertSourceRejected(t, filepath.Join(sources, "link-overlay.qcow2"), "plain regular")
	})
	t.Run("lexically canceled directory", func(t *testing.T) {
		if _, err := backingPath("first.qcow2", "link/../base.qcow2"); err == nil {
			t.Fatal("path with unverified traversed directory was accepted")
		}
	})
}

func TestQCOWChainCannotReadUserData(t *testing.T) {
	if _, err := exec.LookPath("qemu-img"); err != nil {
		t.Skip("qemu-img not installed")
	}
	manager := Manager{Root: t.TempDir(), ReserveBytes: 1}
	if err := os.Mkdir(filepath.Join(manager.Root, "UserData"), 0o700); err != nil {
		t.Fatal(err)
	}
	runQEMUFixture(t, manager.Root, "create", "-f", "qcow2", "UserData/personal.qcow2", "1M")
	runQEMUFixture(t, manager.Root, "create", "-f", "qcow2", "-F", "qcow2", "-b", "UserData/personal.qcow2", "outside.qcow2")
	selection := Selection{SystemID: "lab", Version: "v1", Role: "guest"}
	for _, name := range []string{"outside.qcow2", "UserData/personal.qcow2"} {
		if _, err := manager.Prepare(t.Context(), selection, filepath.Join(manager.Root, name)); err == nil || !strings.Contains(err.Error(), "UserData") {
			t.Fatalf("accepted source %q referring to UserData: %v", name, err)
		}
	}
}

func TestRealFixedImageWithShortFinalBlock(t *testing.T) {
	if _, err := exec.LookPath("qemu-img"); err != nil {
		t.Skip("qemu-img not installed")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "one.raw"), bytes.Repeat([]byte{9}, vhdx.MiB+512), 0o600); err != nil {
		t.Fatal(err)
	}
	runQEMUFixture(t, dir, "convert", "-f", "raw", "-O", "vhdx", "-o", "subformat=fixed,block_size=33554432,block_state_zero=off", "-S", "0", "one.raw", "one.vhdx")
	manager := Manager{Root: t.TempDir(), ReserveBytes: 1}
	if _, err := manager.Prepare(t.Context(), Selection{SystemID: "lab", Version: "v1", Role: "guest"}, filepath.Join(dir, "one.vhdx")); err != nil {
		t.Fatal(err)
	}
}

func runQEMUFixture(t *testing.T, dir string, args ...string) {
	t.Helper()
	command := exec.CommandContext(t.Context(), "qemu-img", args...)
	command.Dir = dir
	if data, err := command.CombinedOutput(); err != nil {
		t.Fatalf("qemu-img %s: %v\n%s", fmt.Sprint(args), err, data)
	}
}

func assertSourceRejected(t *testing.T, image, want string) {
	t.Helper()
	manager := Manager{Root: t.TempDir(), ReserveBytes: 1}
	selection := Selection{SystemID: "lab", Version: "v1", Role: "guest"}
	if _, err := manager.Prepare(t.Context(), selection, image); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("prepare should fail with %q, got %v", want, err)
	}
	if state, err := manager.Status(t.Context(), selection); err != nil || state.Cached || state.Active {
		t.Fatalf("invalid source was installed: %+v, %v", state, err)
	}
}
