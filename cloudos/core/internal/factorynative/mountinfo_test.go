package factorynative

import (
	"strings"
	"testing"
)

func TestMountInfoFindsEscapedFUSESourceAndRejectsUntrustedLiveLoop(t *testing.T) {
	const info = `20 1 0:25 / / rw,relatime - overlay overlay rw
21 20 7:0 / /run/live/rootfs/Cloud\040OS ro,nosuid,nodev - squashfs /dev/loop0 ro
22 20 0:42 / /mnt/Windows\040cache rw,nosuid,nodev - fuseblk /dev/sda4 rw
`
	mounts, err := parseMountInfo(strings.NewReader(info))
	if err != nil || len(mounts) != 3 || mounts[2].target != "/mnt/Windows cache" || !mounts[2].hasOptions("rw", "nosuid", "nodev") {
		t.Fatalf("mounts=%+v err=%v", mounts, err)
	}
	if !validLiveLoop(mounts, "7:0", "/run/live/medium/live/filesystem.squashfs") || validLiveLoop(mounts, "7:0", "/some/windows.vhdx") || validLiveLoop(mounts, "7:1", "/live/filesystem.squashfs") {
		t.Fatal("did not bind loop exception to the live squashfs mount")
	}
	if _, err := parseMountInfo(strings.NewReader("21 20 7:0 / /fake\\00z rw - fuseblk /dev/loop0 ro\n")); err == nil {
		t.Fatal("accepted malformed mountinfo escape")
	}
}
