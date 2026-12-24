package disklayout

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstallRequiresRootApplyAndExactConfirmation(t *testing.T) {
	request := InstallRequest{TargetDisk: "/dev/nvme0n1", SourceRoot: "/run/install-source", CloudGiB: 12}
	state := installTarget{InstallPreview: InstallPreview{TargetDisk: request.TargetDisk, SourceRoot: request.SourceRoot, Confirmation: "current-confirmation"}}
	for _, test := range []struct {
		name, confirm string
		uid           int
		apply, pass   bool
	}{
		{"nonroot", "current-confirmation", 1000, true, false},
		{"no-apply", "current-confirmation", 0, false, false},
		{"no-confirmation", "", 0, true, false},
		{"stale-confirmation", "stale", 0, true, false},
		{"confirmed", "current-confirmation", 0, true, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := request
			request.Apply, request.Confirmation = test.apply, test.confirm
			written := false
			identity, err := runInstall(t.Context(), request, test.uid, func(context.Context, InstallRequest) (installTarget, error) {
				if test.uid != 0 {
					t.Fatal("inspected as non-root")
				}
				return state, nil
			}, func(_ context.Context, target installTarget) (Identity, error) {
				if target.Confirmation != state.Confirmation {
					t.Fatal("unexpected target")
				}
				written = true
				return fixtureIdentity, nil
			})
			if (err == nil) != test.pass || written != test.pass || test.pass && identity != fixtureIdentity {
				t.Fatalf("identity = %+v, written = %t, error = %v", identity, written, err)
			}
		})
	}
}

func TestInstallRejectsIneligibleTarget(t *testing.T) {
	for _, test := range []struct {
		name, fields string
		mounts       []mountEntry
		sourceDisk   string
		pass         bool
	}{
		{"empty", `"tran":"sata"`, nil, "259:0", true},
		{"unknown", `"tran":null`, nil, "259:0", false},
		{"usb", `"tran":"usb"`, nil, "259:0", false},
		{"source-disk", `"tran":"sata"`, nil, "259:0,8:0", false},
		{"mounted", `"tran":"sata"`, []mountEntry{{Number: "8:0", Target: "/mnt/old"}}, "259:0", false},
		{"old-table", `"tran":"sata","pttype":"gpt"`, nil, "259:0", false},
		{"whole-disk-fs", `"tran":"sata","fstype":"ntfs"`, nil, "259:0", false},
		{"old-partition", `"tran":"sata","children":[{"type":"part"}]`, nil, "259:0", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			base := `{"blockdevices":[{"type":"disk","maj:min":"8:0","rm":false,"hotplug":false,"ro":false,` + test.fields + `}]}`
			devices, err := installedFixture(base, "").blockDevices(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if err := verifyEmptyCandidate(devices[0], test.mounts, test.sourceDisk); (err == nil) != test.pass {
				t.Fatalf("unexpected decision: %v", err)
			}
		})
	}
}

func TestInstallFullZeroCheckRejectsNonemptyDataOutsideGPT(t *testing.T) {
	file, err := os.Create(filepath.Join(t.TempDir(), "new-empty.img"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	const size = 8 << 20
	if err := file.Truncate(size); err != nil {
		t.Fatal(err)
	}
	if err := requireZeroDisk(t.Context(), file, size); err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteAt([]byte{1}, size/2); err != nil {
		t.Fatal(err)
	}
	if err := requireZeroDisk(t.Context(), file, size); err == nil {
		t.Fatal("did not detect old data in the middle of the disk")
	}
	short := bytes.NewReader(make([]byte, 512))
	if err := requireZeroDisk(t.Context(), short, size); err == nil {
		t.Fatal("accepted short device")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := requireZeroDisk(ctx, file, size); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled zero check: %v", err)
	}
}

func TestInstallConfirmationChangesWithDeviceAndSource(t *testing.T) {
	original := installTarget{
		InstallPreview: InstallPreview{TargetDisk: "/dev/nvme0n1", SourceRoot: "/media/source", LogicalSectorBytes: 512},
		number:         "259:0",
		sourceDisks:    "8:0",
		diskSeq:        "18",
		sourceMountID:  72,
	}
	original.setConfirmation()
	replacement := original
	replacement.diskSeq = "19"
	replacement.setConfirmation()
	if original.Confirmation == replacement.Confirmation {
		t.Fatal("replacement disk did not invalidate confirmation")
	}
	replacement = original
	replacement.sourceMountID++
	replacement.setConfirmation()
	if original.Confirmation == replacement.Confirmation {
		t.Fatal("source remount did not invalidate confirmation")
	}
}

func TestEraseCandidateOnlyAcceptsDirectUnusedPartitionTable(t *testing.T) {
	const inventory = `{"blockdevices":[{"type":"disk","maj:min":"8:0","rm":false,"hotplug":false,"ro":false,"tran":"sata","pttype":"gpt","ptuuid":"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeee0","size":128000000000,"children":[{"type":"part","name":"sda1","maj:min":"8:1","ro":false,"start":2048,"size":1073741824,"pttype":"gpt","ptuuid":"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeee0","partuuid":"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeee1","fstype":"ntfs"}]}]}`
	devices, err := installedFixture(inventory, "").blockDevices(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	disk := devices[0]
	if err := verifyEraseCandidate(disk, nil, "259:0"); err != nil {
		t.Fatalf("safe existing table rejected: %v", err)
	}
	if err := verifyEmptyCandidate(disk, nil, "259:0"); err == nil {
		t.Fatal("empty path accepted existing table")
	}
	if err := verifyEraseCandidate(disk, []mountEntry{{Number: "8:1"}}, "259:0"); err == nil {
		t.Fatal("accepted mounted child")
	}
	if err := verifyEraseCandidate(disk, nil, "8:0"); err == nil {
		t.Fatal("accepted source disk")
	}
	disk.Children[0].Children = []blockDevice{{Type: "crypt", Number: "253:0"}}
	if err := verifyEraseCandidate(disk, nil, "259:0"); err == nil {
		t.Fatal("accepted stacked device")
	}
}

func TestInstallConfirmationBindsEraseInventoryAndFirmware(t *testing.T) {
	baseline := installTarget{InstallPreview: InstallPreview{TargetDisk: "/dev/sda"}}
	baseline.setConfirmation()
	for _, change := range []func(*installTarget){
		func(target *installTarget) { target.EraseExisting = true },
		func(target *installTarget) { target.partitionFingerprint = "different-gpt" },
		func(target *installTarget) { target.bootID = "different-kernel-boot" },
		func(target *installTarget) {
			target.ExistingPartitions = []InstallPartition{{Device: "/dev/sda1", Filesystem: "ext4"}}
		},
		func(target *installTarget) { target.UEFIReady = true },
		func(target *installTarget) { target.firmwareFingerprint = "changed-boot-order" },
	} {
		changed := baseline
		change(&changed)
		changed.setConfirmation()
		if changed.Confirmation == baseline.Confirmation {
			t.Fatal("confirmation did not bind a destructive option or state change")
		}
	}
}

func TestInstallGPTReadbackRejectsCorruptBackup(t *testing.T) {
	const sector = 4096
	plan, err := PreviewWithSectorSize(128_000_000_000, 12, sector)
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(filepath.Join(t.TempDir(), "sparse.img"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := makeSparse(file); err != nil {
		t.Fatal(err)
	}
	ids := newGPTIDs()
	if err := writeGPT(file, plan, sector, ids); err != nil {
		t.Fatal(err)
	}
	if err := verifyWrittenGPT(file, plan, sector, ids); err != nil {
		t.Fatal(err)
	}
	if _, err := inspectEraseGPT(file, plan.TotalBytes, sector); err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteAt([]byte{0}, int64(plan.TotalBytes-sector)); err != nil {
		t.Fatal(err)
	}
	if err := verifyWrittenGPT(file, plan, sector, ids); err == nil {
		t.Fatal("accepted incorrect backup readback")
	}
	if _, err := inspectEraseGPT(file, plan.TotalBytes, sector); err == nil {
		t.Fatal("accepted a GPT with an invalid backup for erasure")
	}
}

func TestExplicitEraseZerosOnlyConfirmedExtent(t *testing.T) {
	data := bytes.Repeat([]byte{1}, (5<<20)+1)
	writer := installMemoryWriter(data)
	if err := zeroConfirmedDisk(t.Context(), writer, int64(len(data)-1)); err != nil {
		t.Fatal(err)
	}
	if data[len(data)-1] != 1 || !bytes.Equal(data[:len(data)-1], make([]byte, len(data)-1)) {
		t.Fatal("erase did not stay within the confirmed extent")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := zeroConfirmedDisk(ctx, writer, int64(len(data))); !errors.Is(err, context.Canceled) || data[len(data)-1] != 1 {
		t.Fatalf("canceled erase performed a write or returned the wrong error: %v", err)
	}
}

type installMemoryWriter []byte

func (writer installMemoryWriter) WriteAt(data []byte, offset int64) (int, error) {
	return copy(writer[offset:], data), nil
}

func TestInstalledLocalHostname(t *testing.T) {
	for _, initial := range []string{"", "127.0.0.1 localhost\n10.1.2.3 lab-server\n", "127.0.0.1 localhost lab-pc\n"} {
		root, err := os.OpenRoot(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		if err := root.Mkdir("etc", 0755); err != nil {
			t.Fatal(err)
		}
		if err := root.WriteFile("etc/hostname", []byte("lab-pc\n"), 0644); err != nil {
			t.Fatal(err)
		}
		if err := root.WriteFile("etc/hosts", []byte(initial), 0644); err != nil {
			t.Fatal(err)
		}
		if err := writeInstalledConfig(root, fixtureIdentity, "", ""); err != nil {
			t.Fatal(err)
		}
		hosts, err := root.ReadFile("etc/hosts")
		if err != nil || !strings.HasPrefix(string(hosts), initial) || !strings.Contains(string(hosts), "localhost") || strings.Count(string(hosts), "lab-pc") != 1 {
			t.Fatal(string(hosts), err)
		}
	}
}

func TestInstalledConfigStartsUnregisteredAndHasNoDataDisk(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := writeInstalledConfig(root, fixtureIdentity, "", ""); err != nil {
		t.Fatal(err)
	}
	if hosts, err := root.ReadFile("etc/hosts"); err != nil || !strings.Contains(string(hosts), "127.0.1.1 cloudos") {
		t.Fatal(string(hosts), err)
	}
	config, err := root.ReadFile("etc/tci/native-vhdx.json")
	if err != nil {
		t.Fatal(err)
	}
	const configJSON = `{"protocol":1,"identity":{"diskGuid":"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeee0","espPartuuid":"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeee1","cloudPartuuid":"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeee3","cachePartuuid":"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeee4"},"cloud_boot":"","windows_boot":""}`
	if strings.TrimSpace(string(config)) != configJSON {
		t.Fatalf("unexpected installed registration: %s", config)
	}
	control, err := root.Stat("mnt/cloudos-wincache/CloudOS/Control")
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("created cache files without a verified separate cache mount: %v, %v", control, err)
	}
	fstab, err := root.ReadFile("etc/fstab")
	if err != nil || !strings.Contains(string(fstab), "PARTUUID="+fixtureIdentity.CachePARTUUID+" /mnt/cloudos-wincache ntfs-3g rw,") || !strings.Contains(string(fstab), ",norecover,nofail,") ||
		!strings.Contains(string(fstab), "PARTUUID="+fixtureIdentity.CloudPARTUUID+" / ext4 ") || !strings.Contains(string(fstab), "PARTUUID="+fixtureIdentity.ESPPARTUUID+" /boot/efi vfat ") {
		t.Fatalf("unexpected fstab: %s, %v", fstab, err)
	}
	entries, err := root.FS().Open("var/lib/cloudos/userdisk")
	if err != nil {
		t.Fatal(err)
	}
	entries.Close()
	if files, err := os.ReadDir(filepath.Join(dir, "var/lib/cloudos/userdisk")); err != nil || len(files) != 0 {
		t.Fatalf("userdisk files = %v, err = %v", files, err)
	}
	if err := writeInstalledConfig(root, fixtureIdentity, "", ""); err == nil {
		t.Fatal("a second install overwrote the registration")
	}
}
