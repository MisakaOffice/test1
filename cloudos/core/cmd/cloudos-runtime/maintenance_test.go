package main

import (
	"slices"
	"testing"
	"time"
)

func TestMaintenanceReadTimeoutsOutlastNativePrewarmWait(t *testing.T) {
	for _, operation := range []string{"default-boot-status", "pool-inventory", "pool-p3-check", "pool-win-check"} {
		timeout := maintenanceTimeout(operation)
		if timeout <= 30*time.Second || timeout > time.Minute {
			t.Errorf("%s timeout=%v, want more than native prewarm wait and at most one minute", operation, timeout)
		}
	}
	for _, operation := range []string{"pool-add", "pool-p3-update", "capture-export"} {
		if timeout := maintenanceTimeout(operation); timeout <= time.Minute {
			t.Errorf("%s timeout=%v, want long-operation allowance", operation, timeout)
		}
	}
}

func TestMaintenanceInstallPickerOnlyOffersVerifiedTransports(t *testing.T) {
	data := []byte(`{"blockdevices":[{"name":"/dev/sda","type":"disk","size":120000000000,"maj:min":"8:0","rm":false,"ro":false,"hotplug":false,"tran":null},{"name":"/dev/sdb","type":"disk","size":120000000000,"maj:min":"8:16","rm":false,"ro":false,"hotplug":true,"tran":"sata"},{"name":"/dev/nvme0n1","type":"disk","size":120000000000,"maj:min":"259:0","rm":false,"ro":false,"hotplug":false,"tran":"nvme"},{"name":"/dev/sdc","type":"disk","size":120000000000,"maj:min":"8:32","tran":"sata"}]}`)
	disks, err := maintenanceDiskList(data)
	if err != nil || len(disks) != 1 || disks[0].ID != "/dev/nvme0n1" {
		t.Fatalf("unexpected offered disks: %v (%v)", disks, err)
	}
}

func TestMaintenanceEnvironmentUsesKernelMountEvidence(t *testing.T) {
	const live = "1 0 0:1 / / rw - overlay overlay rw\n2 1 11:0 / /run/live/medium ro - iso9660 /dev/sr0 ro\n"
	const installed = "1 0 8:3 / / rw - ext4 /dev/sda3 rw\n"
	for _, test := range []struct{ cmd, mounts, want string }{
		{"quiet boot=live", live, "live"}, {"boot=live", installed, "unknown"}, {"quiet", live, "unknown"},
		{"quiet root=PARTUUID=foo", installed, "installed"}, {"boot=live", "", "unknown"},
	} {
		if got := maintenanceEnvironment(test.cmd, test.mounts); got != test.want {
			t.Errorf("%q %q => %s, want %s", test.cmd, test.mounts, got, test.want)
		}
	}
}

func TestMaintenanceFetchRequiresRAMAndUsesOverlaySource(t *testing.T) {
	const cmd = "boot=live components ip=dhcp cloudos.pxe=1 fetch=http://10.20.30.40:9844/live/filesystem.squashfs"
	const mounts = `1 0 0:1 / / rw - overlay overlay rw,lowerdir=/run/live/rootfs/filesystem.squashfs/,upperdir=/run/live/overlay/rw,workdir=/run/live/overlay/work
2 1 0:2 / /run/live/medium rw - ramfs ram rw
3 1 7:0 / /run/live/rootfs/filesystem.squashfs ro - squashfs /dev/loop0 ro
4 1 0:3 / /run/live/overlay rw - tmpfs tmpfs rw
5 1 8:3 / /run/cloudos-install-source ro - ext4 /dev/sda3 ro
`
	env, source := maintenanceContext(cmd, mounts)
	if env != "live" || source != "/run/live/rootfs/filesystem.squashfs" {
		t.Fatal("wrong fetch source")
	}
	if env, source := maintenanceContext("boot=live", mounts); env != "unknown" || source != "" {
		t.Fatal("invalid fetch exposed source")
	}
	if maintenanceEnvironment("boot=live", mounts) != "unknown" || maintenanceEnvironment(cmd, "1 0 0:1 / / rw - overlay overlay rw\n2 1 0:2 / /run/live/medium ro - ramfs ram ro\n") != "unknown" {
		t.Fatal("incomplete fetch evidence accepted")
	}
}

func TestInstalledPoolCapabilitiesDoNotDependOnLegacyHelperForStandalone(t *testing.T) {
	for _, test := range []struct {
		name                        string
		helper, factory, standalone bool
		pool                        bool
	}{
		{"new-install", false, false, true, true},
		{"registered", true, true, false, true},
		{"registered-no-helper", false, true, false, false},
		{"unregistered-without-installed-proof", true, false, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			caps := installedMaintenanceCapabilities(test.helper, test.factory, test.standalone)
			for _, op := range []string{"pool-p3-check", "pool-p3-start"} {
				if slices.Contains(caps, op) != (test.standalone && !test.factory) {
					t.Fatalf("unexpected %s capability: %v", op, caps)
				}
			}
			if slices.Contains(caps, "pool-deploy-boot") != (test.pool && test.factory) {
				t.Fatalf("unexpected instance deployment capability: %v", caps)
			}
			for _, op := range []string{"pool-inventory", "pool-list", "pool-delete", "pool-rename", "pool-devices", "pool-files", "pool-preview", "pool-add"} {
				if slices.Contains(caps, op) != test.pool {
					t.Errorf("%s capabilities: %v", op, caps)
				}
			}
			if slices.Contains(caps, "systems-list") != test.helper || slices.Contains(caps, "pool-boot") || slices.Contains(caps, "storage-expand") {
				t.Errorf("legacy or unverified write/boot capabilities changed: %v", caps)
			}
		})
	}
}

func TestWindowsCapabilitiesRequireInstalledPoolAndAssets(t *testing.T) {
	for _, installed := range []bool{false, true} {
		for _, assets := range []bool{false, true} {
			caps := installedMaintenanceCapabilities(false, false, installed)
			caps = standaloneWindowsCapabilities(caps, assets)
			for _, op := range []string{"pool-deploy-boot", "pool-win-warm", "pool-win-check", "pool-win-start", "pool-win-return", "pool-win-slot", "pool-win-mode", "pool-win-resolve"} {
				if slices.Contains(caps, op) != (installed && assets) {
					t.Fatalf("installed=%t assets=%t: %s", installed, assets, op)
				}
			}
		}
	}
}
