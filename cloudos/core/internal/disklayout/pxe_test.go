package disklayout

import (
	"encoding/binary"
	"strings"
	"testing"
)

func TestPXELoopMustExposeWholeFileReadOnly(t *testing.T) {
	var status [232]byte
	if wholeReadOnlyLoop(status) {
		t.Fatal("writable loop")
	}
	binary.LittleEndian.PutUint32(status[52:], 5)
	if !wholeReadOnlyLoop(status) {
		t.Fatal("read-only autoclear loop rejected")
	}
	for _, offset := range []int{24, 32} {
		limited := status
		binary.LittleEndian.PutUint64(limited[offset:], 4096)
		if wholeReadOnlyLoop(limited) {
			t.Fatal("partial mapping accepted")
		}
	}
}

const fetchCmd = "boot=live components ip=dhcp cloudos.pxe=1 fetch=http://192.168.12.5:9844/live/filesystem.squashfs hostname=cloudos username=tci live-config.noroot live-config.nottyautologin"

const fetchMounts = `31 1 0:30 / / rw,noatime - overlay overlay rw,lowerdir=/run/live/rootfs/filesystem.squashfs/,upperdir=/run/live/overlay/rw,workdir=/run/live/overlay/work,redirect_dir=on
32 31 0:31 / /run/live/medium rw - ramfs ram rw
33 31 7:0 / /run/live/rootfs/filesystem.squashfs ro,noatime - squashfs /dev/loop0 ro
34 31 0:32 / /run/live/overlay rw - tmpfs tmpfs rw,mode=755
35 31 0:31 / /usr/lib/live/mount/medium rw - ramfs ram rw
36 31 7:0 / /usr/lib/live/mount/rootfs/filesystem.squashfs ro,noatime - squashfs /dev/loop0 ro
`

func TestPXERequiresLiveBootMountChain(t *testing.T) {
	if got := PXEInstallSource(fetchCmd, fetchMounts); got != "/run/live/rootfs/filesystem.squashfs" {
		t.Fatalf("fetch root: %q", got)
	}
	for _, bad := range []string{"", "boot=live cloudos.pxe=1", fetchCmd + " fetch=http://example.org", fetchCmd + " boot=local", strings.Replace(fetchCmd, "192.168.12.5", "host", 1), strings.Replace(fetchCmd, "9844", "9845", 1), strings.Replace(fetchCmd, "ip=dhcp", "ip=none", 1), strings.Replace(fetchCmd, "cloudos.pxe=1", "", 1)} {
		if PXEInstallSource(bad, fetchMounts) != "" {
			t.Errorf("accepted %q", bad)
		}
	}
	for _, change := range [][2]string{
		{"lowerdir=/run/live", "lowerdir=/other"}, {"squashfs/,upperdir", "squashfs:/extra,upperdir"}, {"upperdir=/run/live", "upperdir=/disk"},
		{"ramfs ram", "ext4 /dev/sda1"}, {"0:31 / /usr", "0:42 / /usr"}, {"7:0 / /run", "8:1 / /run"},
		{"ro,noatime", "rw,noatime"}, {"/dev/loop0 ro", "/dev/loop0 rw"}, {"tmpfs tmpfs", "ext4 /dev/sdb1"},
		{"/run/live/medium ", "/other "}, {"/run/live/rootfs/filesystem.squashfs ro", "/run/cloudos-install-source ro"},
	} {
		if PXEInstallSource(fetchCmd, strings.Replace(fetchMounts, change[0], change[1], 1)) != "" {
			t.Errorf("accepted %q", change)
		}
	}
	for _, extra := range []string{"/", "/run/live/medium", "/lib/live/mount/medium", "/run/live/rootfs/filesystem.squashfs/etc", "/run/live/medium/live"} {
		if PXEInstallSource(fetchCmd, fetchMounts+"40 31 8:1 / "+extra+" ro - ext4 /dev/sda1 ro\n") != "" {
			t.Errorf("accepted extra mount %s", extra)
		}
	}
}

func TestPXEBackingIdentityBoundToConfirmation(t *testing.T) {
	medium := mountEntry{ID: 32, Number: "0:31"}
	backing := loopFile{path: "/run/live/medium/live/filesystem.squashfs", mountID: 32, device: "0:31", inode: 101, readOnly: true}
	original := installTarget{sourceMountID: 33, sourceDisks: backing.ramIdentity(medium)}
	if original.sourceDisks == "" {
		t.Fatal("missing source identity")
	}
	original.setConfirmation()
	for _, mutate := range []func(*loopFile){func(file *loopFile) { file.path = "/tmp/filesystem.squashfs" }, func(file *loopFile) { file.device = "8:1" }, func(file *loopFile) { file.mountID++ }, func(file *loopFile) { file.readOnly = false }, func(file *loopFile) { file.inode = 0 }} {
		bad := backing
		mutate(&bad)
		if bad.ramIdentity(medium) != "" {
			t.Errorf("accepted %+v", bad)
		}
	}
	backing.inode++
	replacement := original
	replacement.sourceDisks = backing.ramIdentity(medium)
	replacement.setConfirmation()
	if replacement.Confirmation == original.Confirmation {
		t.Fatal("replacement loop file retained confirmation")
	}
}
