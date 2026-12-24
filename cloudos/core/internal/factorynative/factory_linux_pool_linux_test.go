package factorynative

import (
	"os"
	"path/filepath"
	"testing"
)

func TestManagedLinuxCacheLayout(t *testing.T) {
	if linuxCachePoolName != "CloudOS/Systems" || userDataCacheName != "CloudOS/UserData" {
		t.Fatalf("unexpected cache directories %q %q", linuxCachePoolName, userDataCacheName)
	}
	store := factoryP3DataDiskStore("/cache")
	if store.LinuxDataDir != "/cache/CloudOS/UserData" || store.WindowsDataDir != store.LinuxDataDir {
		t.Fatalf("unexpected personal disk roots: %+v", store)
	}
	if factoryP3DataDiskStore("").LinuxDataDir != "/cloudos-userdata" {
		t.Fatal("changed P3-only data location")
	}
}

func TestManagedLinuxCacheRejectsLinkedParent(t *testing.T) {
	point, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(point, "CloudOS")); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{linuxCachePoolName, userDataCacheName} {
		if _, err := checkManagedCacheDirectory(point, dir, true); err == nil {
			t.Fatal("accepted linked parent")
		}
	}
	if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
		t.Fatal(entries, err)
	}
}
