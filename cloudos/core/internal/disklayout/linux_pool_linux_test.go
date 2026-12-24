package disklayout

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLinuxPoolRegistrationBoundary(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("root-owned registration contract")
	}
	for _, change := range []string{"old", "created", "wrong-disk", "wrong-partition", "wrong-fs", "mount", "link-root", "link-sidecar", "shared-sidecar", "public-root", "public-sidecar", "altered"} {
		t.Run(change, func(t *testing.T) {
			dir := t.TempDir()
			root, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			mount, err := linuxMountID(dir)
			if err != nil {
				t.Fatal(err)
			}
			identity := LinuxPoolIdentity{fixtureIdentity.DiskGUID, fixtureIdentity.CloudPARTUUID, poolUUID}
			if change != "old" {
				if err := createLinuxPool(root, mount, identity); err != nil {
					t.Fatal(err)
				}
				if err := createLinuxPool(root, mount, identity); err == nil {
					t.Fatal("adopted existing pool")
				}
			}
			pool := filepath.Join(dir, "cloudos-linux")
			sidecar := filepath.Join(pool, ".pool.json")
			switch change {
			case "wrong-disk":
				identity.DiskGUID = poolUUID
			case "wrong-partition":
				identity.CloudPARTUUID = poolUUID
			case "wrong-fs":
				identity.FSUUID = fixtureIdentity.CachePARTUUID
			case "mount":
				mount++
			case "link-root", "link-sidecar":
				path := pool
				if change == "link-sidecar" {
					path = sidecar
				}
				if err = os.Rename(path, path+"-old"); err == nil {
					err = os.Symlink(filepath.Base(path)+"-old", path)
				}
			case "shared-sidecar":
				err = os.Link(sidecar, sidecar+"-alias")
			case "public-root":
				err = os.Chmod(pool, 0755)
			case "public-sidecar":
				err = os.Chmod(sidecar, 0644)
			case "altered":
				err = os.WriteFile(sidecar, []byte(`{}`), 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			file, err := openLinuxPool(root, mount, identity)
			if file != nil {
				file.Close()
			}
			if (err == nil) != (change == "created") {
				t.Fatalf("open: %v", err)
			}
		})
	}
}
