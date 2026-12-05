package disklayout

import (
	"errors"
	"math"
	"testing"
)

func TestInstalledCapacityChecksKernelCacheMount(t *testing.T) {
	valid := mountEntry{ID: 22, Target: nativeMounts.Cache, Number: "8:4", Source: "/dev/sda4", Root: "/", Filesystem: "ntfs3"}
	resolve := func(source string) (string, error) {
		if source == "/dev/sda4" {
			return "8:4", nil
		}
		return "", errors.New("unexpected source")
	}
	fuse := valid
	fuse.Number, fuse.Filesystem = "0:29", "fuseblk"
	for _, entry := range []mountEntry{valid, fuse} {
		got, err := installedCapacityCacheMount([]mountEntry{entry}, nativeMounts.Cache, "8:4", resolve)
		if got != entry || err != nil {
			t.Fatalf("valid mount %+v rejected: %v", entry, err)
		}
	}
	if got, err := installedCapacityCacheMount(nil, nativeMounts.Cache, "8:4", resolve); got.ID != 0 || err != nil {
		t.Fatalf("unexpected result for absent cache: %+v, %v", got, err)
	}
	for _, entry := range []mountEntry{
		{ID: 1, Target: nativeMounts.Cache, Number: "8:5", Source: "/dev/sda4", Root: "/", Filesystem: "ntfs3"},
		{ID: 1, Target: nativeMounts.Cache, Number: "8:4", Source: "/dev/sda4", Root: "/sub", Filesystem: "ntfs3"},
		{ID: 1, Target: nativeMounts.Cache, Number: "0:29", Source: "tmpfs", Root: "/", Filesystem: "tmpfs"},
		{ID: 1, Target: nativeMounts.Cache, Number: "0:29", Source: "/dev/sda5", Root: "/", Filesystem: "fuseblk"},
	} {
		if _, err := installedCapacityCacheMount([]mountEntry{entry}, nativeMounts.Cache, "8:4", resolve); err == nil {
			t.Fatalf("invalid mount not rejected: %+v", entry)
		}
	}
	if _, err := installedCapacityCacheMount([]mountEntry{valid, fuse}, nativeMounts.Cache, "8:4", resolve); err == nil {
		t.Fatal("ambiguous mounts accepted")
	}
}

func TestInstalledCapacityChecksFilesystemTotals(t *testing.T) {
	total, free, err := installedCapacityVolume(8192, 2048, 4096, 40*mib)
	if err != nil || total != 32*mib || free != 8*mib {
		t.Fatalf("total=%d free=%d err=%v", total, free, err)
	}
	for _, sample := range [][4]uint64{{0, 0, 4096, 40 * mib}, {8192, 0, 0, 40 * mib}, {8192, 8193, 4096, 40 * mib}, {8192, 0, 4096, 30 * mib}, {math.MaxUint64, 0, 4096, math.MaxUint64}} {
		if _, _, err := installedCapacityVolume(sample[0], sample[1], sample[2], sample[3]); err == nil {
			t.Fatalf("accepted invalid filesystem counters %v", sample)
		}
	}
}
