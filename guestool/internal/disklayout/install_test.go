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
				if target != state {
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

func TestInstalledConfigStartsUnregisteredAndHasNoDataDisk(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := writeInstalledConfig(root, fixtureIdentity); err != nil {
		t.Fatal(err)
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
	if err := writeInstalledConfig(root, fixtureIdentity); err == nil {
		t.Fatal("a second install overwrote the registration")
	}
}
