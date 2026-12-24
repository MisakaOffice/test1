package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strings"
	"testing"
)

type importMediaProbeFixture struct {
	test      *testing.T
	output    string
	err       error
	sequences map[string]string
	calls     int
}

func (fixture *importMediaProbeFixture) Run(_ context.Context, tool Tool, args ...string) (CommandResult, error) {
	fixture.test.Helper()
	if tool != ToolLsblk || !slices.Equal(args, []string{"-J", "-b", "-o", "NAME,PATH,TYPE,RM,TRAN,SIZE,FSTYPE,LABEL,UUID,PARTUUID,PTUUID,SERIAL,WWN,MAJ:MIN,MOUNTPOINT,MOUNTPOINTS"}) {
		fixture.test.Fatalf("unexpected import media probe: %q %q", tool, args)
	}
	fixture.calls++
	return CommandResult{Stdout: fixture.output}, fixture.err
}

func useImportMediaProbe(t *testing.T, output string) *importMediaProbeFixture {
	t.Helper()
	fixture := &importMediaProbeFixture{test: t, output: output, sequences: make(map[string]string)}
	previousRunner, previousRead := newDiskRunner, readImportMediaSysfs
	newDiskRunner = func() commandRunner { return fixture }
	readImportMediaSysfs = func(name string) ([]byte, error) {
		sequence, found := fixture.sequences[name]
		if !found {
			return nil, fs.ErrNotExist
		}
		return []byte(sequence + "\n"), nil
	}
	t.Cleanup(func() { newDiskRunner, readImportMediaSysfs = previousRunner, previousRead })
	return fixture
}

func TestListImportMediaFindsUSBWholeDisksAndPartitions(t *testing.T) {
	useImportMediaProbe(t, `{"blockdevices":[
		{"name":"sdb","path":"/dev/sdb","type":"disk","rm":0,"tran":"usb","maj:min":"8:16","fstype":"vfat","size":100000,"children":[
			{"name":"sdb1","path":"/dev/sdb1","type":"part","rm":false,"maj:min":"8:17","size":"9007199254740993","fstype":"exfat","label":"课堂镜像","mountpoints":[null,"/run/media/user/images","/tci-backups"]},
			{"name":"sdb2","type":"part","maj:min":"8:18","size":8192,"fstype":"vfat"},
			{"name":"sdb3","type":"part","maj:min":"8:19","size":8192,"fstype":"btrfs"},
			{"name":"sdb4","type":"part","maj:min":"8:20","size":8192,"fstype":"ext4","children":[
				{"name":"dm-0","type":"crypt","maj:min":"253:0","size":8192,"fstype":"ext4"}
			]},
			{"name":"dm-1","type":"lvm","maj:min":"253:1","size":8192,"fstype":"ext4"}
		]},
		{"name":"sdc","type":"disk","rm":true,"maj:min":"8:32","size":16384,"fstype":"ntfs"},
		{"name":"sdd","type":"disk","rm":"1","maj:min":"8:48","size":16384,"fstype":"ext2"},
		{"name":"sde","type":"disk","rm":1,"maj:min":"8:64","size":16384,"fstype":"ext3"},
		{"name":"sdf","type":"disk","rm":"false","tran":"usb","maj:min":"8:80","size":16384,"fstype":"ext4"},
		{"name":"sda","type":"disk","rm":"0","tran":"sata","maj:min":"8:0","children":[
			{"name":"sda1","type":"part","rm":true,"tran":"usb","maj:min":"8:1","size":8192,"fstype":"ntfs"}
		]},
		{"name":"loop0","type":"loop","rm":true,"maj:min":"7:0","size":8192,"fstype":"ext4"},
		{"name":"sr0","type":"rom","rm":true,"tran":"usb","maj:min":"11:0","size":8192,"fstype":"vfat"}
	]}`)

	devices, err := ListImportMedia(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	wantFilesystems := map[string]string{"/dev/sdb1": "exfat", "/dev/sdb2": "vfat", "/dev/sdc": "ntfs", "/dev/sdd": "ext2", "/dev/sde": "ext3", "/dev/sdf": "ext4"}
	if len(devices) != len(wantFilesystems) {
		t.Fatalf("devices = %+v, want just the supported USB volumes", devices)
	}
	for _, device := range devices {
		if wantFilesystems[device.Path] != device.Filesystem {
			t.Errorf("unexpected device: %+v", device)
		}
		if device.Path == "/dev/sdb1" && (device.Label != "课堂镜像" || device.SizeBytes != 9007199254740993 || device.MajorMinor != "8:17") {
			t.Errorf("partition metadata: %+v", device)
		}
		if device.Label == "" || strings.Contains(device.Label, "/dev/") {
			t.Errorf("missing or unsafe label: %+v", device)
		}
	}
}

func TestListImportMediaRejectsEntireSystemDisk(t *testing.T) {
	for _, test := range []struct {
		name    string
		blocked string
	}{
		{"live secondary mount", `"fstype":"vfat","mountpoints":[null,"/media/ordinary","/run/live/medium"]`},
		{"legacy live mount", `"fstype":"vfat","mountpoint":"/lib/live/mount/medium"`},
		{"live nested mount", `"mountpoints":"/media/ordinary\n/run/live/medium/persistence"`},
		{"tci", `"mountpoints":["/tci"]`},
		{"tci nested mount", `"mountpoints":["/tci/systems"]`},
		{"root through device mapper", `"children":[{"type":"crypt","mountpoints":["/"]}]`},
		{"efi", `"mountpoints":["/boot/efi"]`},
		{"swap signature", `"fstype":"swap"`},
		{"active swap", `"mountpoints":["[SWAP]"]`},
	} {
		t.Run(test.name, func(t *testing.T) {
			useImportMediaProbe(t, fmt.Sprintf(`{"blockdevices":[
				{"name":"sdb","type":"disk","maj:min":"8:16","rm":true,"children":[
					{"name":"sdb2","type":"part","maj:min":"8:18","size":8192,"fstype":"exfat"}
				]},
				{"name":"sdb","type":"disk","maj:min":"8:16","rm":true,"children":[
					{"name":"sdb1","type":"part","maj:min":"8:17","size":8192,%s}
				]},
				{"name":"sdc","type":"disk","maj:min":"8:32","rm":0,"tran":"usb","size":8192,"fstype":"ntfs"}
			]}`, test.blocked))
			devices, err := ListImportMedia(context.Background())
			if err != nil || len(devices) != 1 || devices[0].Path != "/dev/sdc" {
				t.Fatalf("devices = %+v, error = %v; want only independent disk", devices, err)
			}
		})
	}
}

func TestListImportMediaDeduplicatesRowsWithoutCollidingClones(t *testing.T) {
	const diskTemplate = `{"name":%q,"type":"disk","rm":1,"maj:min":%q,"size":4096,"fstype":"vfat","uuid":"identical-fs-uuid","serial":"identical-serial"}`
	first := fmt.Sprintf(diskTemplate, "sdb", "8:16")
	second := fmt.Sprintf(diskTemplate, "sdc", "8:32")
	probe := useImportMediaProbe(t, `{"blockdevices":[`+first+`,`+second+`,`+first+`]}`)

	devices, err := ListImportMedia(context.Background())
	if err != nil || len(devices) != 2 {
		t.Fatalf("devices = %+v, error = %v; want two unique volumes", devices, err)
	}
	if devices[0].ID == devices[1].ID || devices[0].Label == devices[1].Label {
		t.Fatalf("identical media could not be distinguished: %+v", devices)
	}
	safeID := regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)
	for _, device := range devices {
		if !safeID.MatchString(device.ID) || strings.Contains(device.ID, device.MajorMinor) {
			t.Errorf("unsafe ID: %q", device.ID)
		}
		encoded, err := json.Marshal(device)
		if err != nil {
			t.Fatal(err)
		}
		var public map[string]any
		if err := json.Unmarshal(encoded, &public); err != nil {
			t.Fatal(err)
		}
		if len(public) != 4 || public["id"] != device.ID || public["label"] != device.Label || public["filesystem"] != "vfat" || public["sizeBytes"] != float64(4096) || strings.Contains(string(encoded), device.Path) || strings.Contains(string(encoded), device.MajorMinor) {
			t.Errorf("unexpected public device JSON: %s", encoded)
		}
	}
	probe.output = `{"blockdevices":[` + second + `,` + first + `]}`
	again, err := ListImportMedia(context.Background())
	if err != nil || !slices.Equal(devices, again) {
		t.Fatalf("device IDs or order changed after reordering: %+v => %+v (%v)", devices, again, err)
	}
}

func TestListImportMediaRejectsConflictingDiskRows(t *testing.T) {
	useImportMediaProbe(t, `{"blockdevices":[
		{"name":"sdb","type":"disk","rm":1,"maj:min":"8:16","serial":"before","children":[
			{"name":"sdb1","type":"part","maj:min":"8:17","size":4096,"fstype":"vfat"}
		]},
		{"name":"sdb","type":"disk","rm":1,"maj:min":"8:16","serial":"after","children":[
			{"name":"sdb2","type":"part","maj:min":"8:18","size":4096,"fstype":"vfat"}
		]}
	]}`)
	if devices, err := ListImportMedia(context.Background()); err != nil || len(devices) != 0 {
		t.Fatalf("devices = %+v, error = %v; want conflicting disk to be excluded", devices, err)
	}
}

func TestResolveImportMediaDeviceRevalidatesCurrentIdentity(t *testing.T) {
	const diskTemplate = `{"blockdevices":[{"name":"sdb","type":"disk","rm":false,"tran":"usb","maj:min":"8:16","children":[
		{"name":"sdb1","type":"part","maj:min":"8:17","size":4096,"fstype":"ntfs","uuid":%q,"mountpoints":%s}
	]}]}`
	const sequencePath = "/sys/dev/block/8:16/diskseq"
	ctx := context.Background()
	probe := useImportMediaProbe(t, fmt.Sprintf(diskTemplate, "old-volume", `null`))
	probe.sequences[sequencePath] = "11"
	listed := func() ImportMediaDevice {
		t.Helper()
		devices, err := ListImportMedia(ctx)
		if err != nil || len(devices) != 1 {
			t.Fatalf("devices = %+v, error = %v; want one device", devices, err)
		}
		return devices[0]
	}
	rejected := func(id string) {
		t.Helper()
		calls := probe.calls
		device, err := resolveImportMediaDevice(ctx, id)
		if err == nil || device != (ImportMediaDevice{}) || probe.calls != calls+1 {
			t.Fatalf("resolve(%q) = %+v, %v after %d probes; want rejection after fresh probe", id, device, err, probe.calls-calls)
		}
	}
	first := listed()
	if found, err := resolveImportMediaDevice(ctx, first.ID); err != nil || found != first {
		t.Fatalf("resolve known device = %+v, %v; want %+v", found, err, first)
	}
	rejected(first.Path)
	rejected(first.MajorMinor)

	probe.output = fmt.Sprintf(diskTemplate, "new-volume", `null`)
	rejected(first.ID)
	second := listed()

	probe.sequences[sequencePath] = "12"
	rejected(second.ID)
	third := listed()

	probe.output = fmt.Sprintf(diskTemplate, "new-volume", `["/tci/cache"]`)
	rejected(third.ID)
	probe.output = `{"blockdevices":[]}`
	rejected(third.ID)
}

func TestListImportMediaReportsProbeFailures(t *testing.T) {
	ctx := context.Background()
	probe := useImportMediaProbe(t, `{"blockdevices":[]}`)
	if devices, err := ListImportMedia(ctx); err != nil || devices == nil || len(devices) != 0 {
		t.Errorf("empty inventory: %+v, %v", devices, err)
	}
	probe.err = errors.New("lsblk unavailable")
	if _, err := ListImportMedia(ctx); !errors.Is(err, probe.err) {
		t.Errorf("probe error = %v, want %v", err, probe.err)
	}
	probe.err = nil
	probe.output = `{"blockdevices":[`
	if _, err := ListImportMedia(ctx); err == nil {
		t.Error("accepted malformed inventory")
	}
}
