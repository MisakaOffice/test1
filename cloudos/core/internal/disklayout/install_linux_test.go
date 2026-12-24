package disklayout

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstallerSourceRequiresCompleteTreeAndNoPriorRegistration(t *testing.T) {
	requireRootSourceFixture(t)
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := checkSourceTree(root); err == nil {
		t.Fatal("accepted an empty source tree")
	}
	populateSourceTreeFixture(t, root)
	if err := checkSourceTree(root); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile("etc/tci/native-vhdx.json", []byte("old registration"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := checkSourceTree(root); err == nil {
		t.Fatal("accepted a previously installed source")
	}
}

func TestInstallerSourceRequiresSystemsHelper(t *testing.T) {
	requireRootSourceFixture(t)
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	populateSourceTreeFixture(t, root)
	const systems = "usr/local/libexec/cloudos-systems"
	if err := root.Chmod(systems, 0644); err != nil {
		t.Fatal(err)
	}
	if err := checkSourceTree(root); err == nil || !strings.Contains(err.Error(), systems) {
		t.Fatalf("expected non-executable systems helper to fail preflight: %v", err)
	}
	if err := root.Remove(systems); err != nil {
		t.Fatal(err)
	}
	if err := checkSourceTree(root); err == nil || !strings.Contains(err.Error(), systems) {
		t.Fatalf("expected missing systems helper to fail preflight: %v", err)
	}
}

func TestInstallerSourceRejectsWritableCriticalDirectoriesBeforeConfirmation(t *testing.T) {
	requireRootSourceFixture(t)
	for _, directory := range []string{".", "boot", "etc", "etc/tci", "var", "mnt"} {
		t.Run(directory, func(t *testing.T) {
			root, err := os.OpenRoot(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			populateSourceTreeFixture(t, root)
			if err := root.Chmod(directory, 0775); err != nil {
				t.Fatal(err)
			}
			if err := checkSourceTree(root); err == nil || !strings.Contains(err.Error(), directory) {
				t.Fatalf("writable source directory %s was not rejected specifically: %v", directory, err)
			}
			if info, err := root.Stat(directory); err != nil || info.Mode().Perm() != 0775 {
				t.Fatalf("source inspection modified %s: %v, %v", directory, info, err)
			}
		})
	}
}

func TestInstallerSourceRejectsNonemptyInstallMountpointBeforeConfirmation(t *testing.T) {
	requireRootSourceFixture(t)
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	populateSourceTreeFixture(t, root)
	if err := root.Mkdir("boot/efi", 0755); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile("boot/efi/unexpected", []byte("existing file"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := checkSourceTree(root); err == nil {
		t.Fatal("preflight accepted a source that cannot be mounted as the installed layout")
	}
}

func requireRootSourceFixture(t *testing.T) {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("root is required to create a source tree with the production ownership policy")
	}
}

func populateSourceTreeFixture(t *testing.T, root *os.Root) {
	t.Helper()
	for _, directory := range []string{"etc/tci", "usr/lib/systemd", "usr/local/libexec", "boot", "var", "mnt"} {
		if err := root.MkdirAll(directory, 0755); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{
		"usr/lib/systemd/systemd", "usr/local/libexec/cloudos-runtime", "usr/local/libexec/cloudos-systems", "usr/local/libexec/cloudos-fleet",
		"boot/vmlinuz-6.1-cloudos", "boot/initrd.img-6.1-cloudos",
	} {
		if err := root.WriteFile(file, []byte("fixture"), 0755); err != nil {
			t.Fatal(err)
		}
	}
}

func TestInstallerMountDirectoriesRejectStagedSymlink(t *testing.T) {
	rootPath := t.TempDir()
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.Mkdir("boot", 0755); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(rootPath, "boot", "efi")); err != nil {
		t.Fatal(err)
	}
	if err := verifyMountDirectory(root, "boot/efi"); err == nil {
		t.Fatal("accepted a staged mountpoint symlink")
	}
}

func TestLowLevelPartitionProbeRejectsNestedOrUnexpectedSignatures(t *testing.T) {
	for _, test := range []struct {
		name, output, filesystem string
		status                   int
		valid                    bool
	}{
		{"no-signature", "", "", 2, true},
		{"expected-ext4", "DEVNAME=/proc/self/fd/3\nUUID=root\nTYPE=ext4\nUSAGE=filesystem\n", "ext4", 0, true},
		{"independent-gpt-with-parent-guid", "DEVNAME=/proc/self/fd/3\nPTUUID=" + fixtureIdentity.DiskGUID + "\nPTTYPE=gpt\n", "", 0, false},
		{"gpt-and-expected-filesystem", "TYPE=ntfs\nPTTYPE=gpt\n", "ntfs", 0, false},
		{"existing-filesystem-on-new-partition", "TYPE=ext4\n", "", 0, false},
		{"wrong-filesystem", "TYPE=ntfs\n", "ext4", 0, false},
		{"inconsistent-result", "TYPE=ntfs\n", "", 2, false},
		{"missing-filesystem", "", "ntfs", 2, false},
		{"ambiguous-probe", "", "", 8, false},
		{"failed-probe", "", "", 4, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := verifyPartitionProbe([]byte(test.output), test.status, test.filesystem); (err == nil) != test.valid {
				t.Fatalf("unexpected signature probe result: %v", err)
			}
		})
	}
}
