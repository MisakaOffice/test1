package main

import "testing"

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
