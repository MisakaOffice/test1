package linuxboot_test

import (
	"slices"
	"strings"
	"testing"

	"clouddesktop/cloudos/core/internal/linuxboot"
)

const (
	instance = "0123456789abcdef0123456789abcdef"
	hostUUID = "d89f6445-db31-49d0-a822-12198568539a"
	fsUUID   = "c5f4cd0d-3312-48ba-997b-e05342bfb937"
	base     = "/cloudos-linux/" + instance + "/"
)

func inventory(slots ...string) (linuxboot.Manifest, linuxboot.Pool) {
	manifest := linuxboot.Manifest{InstanceID: instance, HostPARTUUID: hostUUID}
	for _, slot := range slots {
		for _, name := range []string{"kernel", "initrd", "root.ext4"} {
			manifest.Files = append(manifest.Files, base+slot+"/"+name)
		}
	}
	return manifest, linuxboot.Pool{PartitionTable: "gpt", PARTUUID: hostUUID, Filesystem: "ext4", FSUUID: fsUUID}
}

func TestMenuEntry(t *testing.T) {
	manifest, pool := inventory("v1", "v0")
	slices.Reverse(manifest.Files)
	for _, slot := range []string{"v0", "v1"} {
		for _, mode := range []string{"restore", "persist"} {
			entry, err := linuxboot.MenuEntry(manifest, pool, slot, mode)
			if err != nil {
				t.Fatal(err)
			}
			id := "cloudos-linux-" + instance + "-" + slot + "-" + mode
			want := "menuentry 'CloudOS Linux " + instance + " " + slot + " " + mode + "' --id " + id + " {\n" +
				"  if search --no-floppy --fs-uuid --set=root " + fsUUID + "; then\n" +
				"    linux " + base + slot + "/kernel boot=cloudos root=cloudos cloudos.host=" + hostUUID + " cloudos.instance=" + instance + " cloudos.slot=" + slot + " cloudos.mode=" + mode + " console=ttyS0,115200 console=tty0 ro\n" +
				"    initrd " + base + slot + "/initrd\n  fi\n}\n"
			if entry.ID != id || entry.Fragment != want {
				t.Fatalf("wrong entry for %s/%s: %+v", slot, mode, entry)
			}
		}
	}
}

func TestV0Only(t *testing.T) {
	manifest, pool := inventory("v0")
	if err := linuxboot.Validate(manifest, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := linuxboot.MenuEntry(manifest, pool, "v0", "restore"); err != nil {
		t.Fatal(err)
	}
	requireNoEntry(t, manifest, pool, "v1", "restore")
	for _, slot := range []string{"", "v2", "../v0", "v0\n}"} {
		requireNoEntry(t, manifest, pool, slot, "restore")
	}
	for _, mode := range []string{"", "rw", "persist init=/bin/sh", "restore; reboot"} {
		requireNoEntry(t, manifest, pool, "v0", mode)
	}
}

func TestInventoryRejectsPhysicalCachePaths(t *testing.T) {
	manifest, pool := inventory("v0")
	manifest.Files[2] = "/CloudOS/Systems/Linux-" + instance + "/v0/root.ext4"
	requireNoEntry(t, manifest, pool, "v0", "restore")
}

func requireNoEntry(t *testing.T, manifest linuxboot.Manifest, pool linuxboot.Pool, slot, mode string) {
	t.Helper()
	if entry, err := linuxboot.MenuEntry(manifest, pool, slot, mode); err == nil || entry != (linuxboot.Entry{}) {
		t.Fatalf("invalid input produced entry=%+v err=%v", entry, err)
	}
}

func requireInvalid(t *testing.T, manifest linuxboot.Manifest, pool linuxboot.Pool) {
	t.Helper()
	if err := linuxboot.Validate(manifest, pool); err == nil {
		t.Fatal("accepted invalid resource manifest or pool")
	}
	requireNoEntry(t, manifest, pool, "v0", "restore")
}

func TestRejectUnboundIdentity(t *testing.T) {
	for _, id := range []string{"alpha", "beta", strings.Repeat("0", 32), strings.ToUpper(instance), instance[:31], instance + "0", instance[:31] + "g"} {
		manifest, pool := inventory("v0")
		manifest.InstanceID = id
		for index, file := range manifest.Files {
			manifest.Files[index] = strings.Replace(file, instance, id, 1)
		}
		requireInvalid(t, manifest, pool)
	}
	for _, bad := range []string{"", "abc12345-01", strings.ToUpper(hostUUID), strings.ReplaceAll(hostUUID, "-", ""), hostUUID + "\n", "00000000-0000-0000-0000-000000000000"} {
		manifest, pool := inventory("v0")
		pool.FSUUID = bad
		requireInvalid(t, manifest, pool)
		pool.FSUUID = fsUUID
		manifest.HostPARTUUID, pool.PARTUUID = bad, bad
		requireInvalid(t, manifest, pool)
	}
	manifest, pool := inventory("v0")
	for _, modify := range []func(*linuxboot.Pool){
		func(pool *linuxboot.Pool) { pool.PARTUUID = "f5f4cd0d-3312-48ba-997b-e05342bfb937" },
		func(pool *linuxboot.Pool) { pool.FSUUID = hostUUID },
		func(pool *linuxboot.Pool) { pool.Filesystem = "xfs" },
		func(pool *linuxboot.Pool) { pool.PartitionTable = "dos" },
	} {
		bad := pool
		modify(&bad)
		requireInvalid(t, manifest, bad)
	}
}

func TestExactInventory(t *testing.T) {
	manifest, pool := inventory("v0", "v1")
	for index := range manifest.Files {
		bad := manifest
		bad.Files = slices.Delete(slices.Clone(manifest.Files), index, index+1)
		requireInvalid(t, bad, pool)
	}
	for _, badFile := range []string{base + "v0//kernel", base + "v1/../v0/kernel", base + "v0/kernel; reboot", base + "v0/initrd", base + "v2/kernel", "/boot/kernel"} {
		bad := manifest
		bad.Files = slices.Clone(manifest.Files)
		bad.Files[0] = badFile
		requireInvalid(t, bad, pool)
	}
	manifest.Files = append(manifest.Files, base+"v1/initrd")
	requireInvalid(t, manifest, pool)
	manifest, pool = inventory("v1")
	requireInvalid(t, manifest, pool)
}
