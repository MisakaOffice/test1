package disklayout

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

var fixtureIdentity = Identity{
	DiskGUID:      "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeee0",
	ESPPARTUUID:   "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeee1",
	CloudPARTUUID: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeee3",
	CachePARTUUID: "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeee4",
}

var fixtureMounts = Mounts{ESP: "/boot/efi", Cloud: "/", Cache: "/mnt/cloudos-wincache"}

const fixtureBlocks = `{"blockdevices":[
  {"name":"nvme0n1","type":"disk","maj:min":"259:0","rm":false,"hotplug":false,"ro":false,"tran":"nvme","pttype":"gpt","ptuuid":"AAAAAAAA-BBBB-CCCC-DDDD-EEEEEEEEEEE0","fstype":null,"log-sec":512,"size":128000000000,"children":[
    {"name":"nvme0n1p1","type":"part","maj:min":"259:1","ro":false,"parttype":"c12a7328-f81f-11d2-ba4b-00a0c93ec93b","partuuid":"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeee1","start":2048,"size":536870912,"fstype":"vfat"},
    {"name":"nvme0n1p2","type":"part","maj:min":"259:2","ro":false,"parttype":"e3c9e316-0b5c-4db8-817d-f92df00215ae","partuuid":"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeee2","start":1050624,"size":16777216,"fstype":null},
    {"name":"nvme0n1p3","type":"part","maj:min":"259:3","ro":false,"parttype":"0fc63daf-8483-4772-8e79-3d69d8477de4","partuuid":"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeee3","start":1083392,"size":12884901888,"fstype":"ext4"},
    {"name":"nvme0n1p4","type":"part","maj:min":"259:4","ro":false,"parttype":"ebd0a0a2-b9e5-4433-87c0-68b6b72699c7","partuuid":"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeee4","start":26249216,"size":114559025152,"fstype":"ntfs"}
  ]},
  {"name":"sda","type":"disk","maj:min":"8:0","rm":true,"hotplug":true,"tran":"usb","pttype":"gpt","ptuuid":"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeee5","children":[
    {"name":"sda1","type":"part","maj:min":"8:1","partuuid":"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeee6","fstype":"ext4"}
  ]}
]}`

const fixtureMountTable = `{"filesystems":[
  {"id":29,"target":"/","source":"/dev/root","fstype":"ext4","fsroot":"/","maj:min":"259:3","vfs-options":"rw,relatime","fs-options":"rw,errors=remount-ro"},
  {"id":31,"target":"/boot/efi","source":"/dev/nvme0n1p1","fstype":"vfat","fsroot":"/","maj:min":"259:1","vfs-options":"ro,relatime","fs-options":"rw"},
  {"id":33,"target":"/mnt/cloudos-wincache","source":"/dev/nvme0n1p4","fstype":"ntfs3","fsroot":"/","maj:min":"259:4","vfs-options":"rw,nosuid","fs-options":"rw,uid=0"},
  {"id":34,"target":"/mnt/optional-repo","source":"/dev/sda1","fstype":"ext4","fsroot":"/","maj:min":"8:1","vfs-options":"ro","fs-options":"ro"}
]}`

func installedFixture(blocks, mounts string) installedInspector {
	const disk = "/sys/devices/pci0000:00/0000:00:01.0/nvme/nvme0/nvme0n1"
	return installedInspector{
		run: func(_ context.Context, tool string, _ ...string) ([]byte, error) {
			switch tool {
			case "lsblk":
				return []byte(blocks), nil
			case "findmnt":
				return []byte(mounts), nil
			default:
				return nil, fmt.Errorf("unexpected inspection tool %q", tool)
			}
		},
		block: func(number string, partition bool) (blockLocation, error) {
			if number == "259:0" && !partition {
				return blockLocation{path: disk}, nil
			}
			for index := 1; index <= 4; index++ {
				if partition && number == fmt.Sprintf("259:%d", index) {
					return blockLocation{path: fmt.Sprintf("%s/nvme0n1p%d", disk, index), partition: index}, nil
				}
			}
			return blockLocation{}, errors.New("unknown sysfs device")
		},
		mountID: func(path string) (uint64, error) {
			switch path {
			case "/":
				return 29, nil
			case "/boot/efi":
				return 31, nil
			case "/mnt/cloudos-wincache":
				return 33, nil
			default:
				return 0, errors.New("unknown mount")
			}
		},
		sourceDevice: func(path string) (string, error) {
			if path == "/dev/nvme0n1p4" || path == "/dev/disk/by-partuuid/"+fixtureIdentity.CachePARTUUID {
				return "259:4", nil
			}
			return "", errors.New("not the cache device")
		},
		partition: func(context.Context, blockDevice) error { return nil },
	}
}

func TestValidateInstalledSupportsRootAndNTFSDrivers(t *testing.T) {
	expected := fixtureIdentity
	expected.CachePARTUUID = strings.ToUpper(expected.CachePARTUUID)
	for _, filesystem := range []string{"ntfs3", "fuseblk"} {
		t.Run(filesystem, func(t *testing.T) {
			table := strings.Replace(fixtureMountTable, `"ntfs3"`, `"`+filesystem+`"`, 1)
			if filesystem == "fuseblk" {
				table = strings.Replace(table, "/dev/nvme0n1p4", "/dev/disk/by-partuuid/"+fixtureIdentity.CachePARTUUID, 1)
			}
			for _, blocks := range []string{fixtureBlocks, strings.Replace(fixtureBlocks, `"log-sec":512`, `"log-sec":4096`, 1)} {
				if err := validateInstalled(t.Context(), fixtureMounts, expected, installedFixture(blocks, table)); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestStandaloneCacheRequiresRegisteredRootAndMountedP4(t *testing.T) {
	offline := strings.Replace(fixtureMountTable, `  {"id":33,"target":"/mnt/cloudos-wincache","source":"/dev/nvme0n1p4","fstype":"ntfs3","fsroot":"/","maj:min":"259:4","vfs-options":"rw,nosuid","fs-options":"rw,uid=0"},`+"\n", "", 1)
	mounted := strings.Replace(fixtureMountTable, "rw,nosuid", "rw,nosuid,nodev", 1)
	fuse := strings.Replace(strings.Replace(mounted, `"ntfs3"`, `"fuseblk"`, 1), `"259:4"`, `"0:42"`, 1)
	for _, test := range []struct {
		name, mounts string
		wantError    bool
	}{
		{"verified-ntfs3", mounted, false},
		{"installer-fuse-with-synthetic-number", fuse, false},
		{"missing-p4-not-root-directory", offline, true},
		{"foreign-root", strings.Replace(mounted, `"259:3"`, `"8:1"`, 1), true},
		{"alternate-p4-mount", strings.Replace(fuse, `/mnt/cloudos-wincache`, `/run/other-cache`, 1), true},
		{"overmounted-control", strings.Replace(mounted, `/mnt/optional-repo`, `/var/lib`, 1), true},
		{"read-only-cache", strings.Replace(fuse, `rw,nosuid,nodev`, `ro,nosuid,nodev`, 1), true},
		{"forced-cache", strings.Replace(fuse, `rw,nosuid,nodev`, `rw,nosuid,nodev,force`, 1), true},
		{"missing-nodev", fixtureMountTable, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			probe := installedFixture(fixtureBlocks, test.mounts)
			devices, err := probe.blockDevices(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			disk, err := matchInstalledDisk(devices, fixtureIdentity, probe.block)
			if err != nil {
				t.Fatal(err)
			}
			mounts, err := probe.mountTable(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := verifyStandaloneMounts(mounts, disk, probe, 29); (err != nil) != test.wantError {
				t.Fatalf("unexpected mount verdict: %v", err)
			}
			_, err = verifyStandaloneMounts(mounts, disk, probe, 29)
			if got := errors.Is(err, ErrCacheReadOnly); got != (test.name == "read-only-cache") {
				t.Fatalf("read-only repair verdict = %v for %v", got, err)
			}
		})
	}
}

func TestCacheMountStateSeparatesRepairFromWritablePool(t *testing.T) {
	other := errors.New("foreign mount")
	if cacheMountState(ErrCacheReadOnly, false) == nil || cacheMountState(nil, false) != nil || cacheMountState(other, true) != other {
		t.Fatal("normal pool must reject read-only and foreign mounts")
	}
	if cacheMountState(ErrCacheReadOnly, true) != nil || cacheMountState(nil, true) == nil {
		t.Fatal("repair pool must accept only the read-only fallback")
	}
}

func TestStandalonePartitionInventoryWithUnreportedParentUUID(t *testing.T) {
	probe := installedFixture(fixtureBlocks, fixtureMountTable)
	devices, err := probe.blockDevices(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for index := range devices[0].Children {
		devices[0].Children[index].TableType = "gpt"
	}
	if _, err := matchInstalledDisk(standalonePartitionInventory(devices, fixtureIdentity), fixtureIdentity, probe.block); err != nil {
		t.Fatal(err)
	}
	devices[0].Children[0].TableGUID = "aabbccdd-1111-2222-3333-444455556666"
	if _, err := matchInstalledDisk(standalonePartitionInventory(devices, fixtureIdentity), fixtureIdentity, probe.block); err == nil {
		t.Fatal("accepted a conflicting partition table identity")
	}
}

func TestStandaloneRegistrationIsOnlyForUnprovisionedInstalls(t *testing.T) {
	const registration = `{"protocol":1,"identity":{"diskGuid":"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeee0","espPartuuid":"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeee1","cloudPartuuid":"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeee3","cachePartuuid":"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeee4"},"cloud_boot":"0001","windows_boot":""}`
	if got, err := parseStandaloneRegistration([]byte(registration)); err != nil || got != fixtureIdentity {
		t.Fatalf("installer registration was not recognized: %+v (%v)", got, err)
	}
	for _, raw := range []string{
		strings.Replace(registration, `"windows_boot":""`, `"windows_boot":"0002"`, 1),
		strings.Replace(registration, `"cloud_boot":"0001"`, `"cloud_boot":"garbage"`, 1),
		strings.Replace(registration, `"protocol":1`, `"protocol":1,"Protocol":1`, 1),
		strings.Replace(registration, `"windows_boot":""`, `"windows_boot":"","bindings":[]`, 1),
		strings.Replace(registration, `"windows_boot":""`, `"windows_boot":null`, 1),
		registration + `{}`,
	} {
		if got, err := parseStandaloneRegistration([]byte(raw)); err == nil {
			t.Errorf("unexpected registration accepted: %+v from %s", got, raw)
		}
	}
}

func blocksWithInheritedGPT() string {
	return strings.ReplaceAll(fixtureBlocks, `,"ro":false,"parttype":`,
		`,"ro":false,"pttype":"gpt","ptuuid":"`+fixtureIdentity.DiskGUID+`","parttype":`)
}

func TestValidateInstalledHandlesDebianInheritedParentTable(t *testing.T) {
	blocks := blocksWithInheritedGPT()
	for _, test := range []struct {
		name, blocks string
		valid        bool
	}{
		{"four-inherited-table-ids", blocks, true},
		{"foreign-partition-table-uuid", strings.Replace(blocks, `"ptuuid":"`+fixtureIdentity.DiskGUID+`"`, `"ptuuid":"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeee7"`, 1), false},
		{"non-gpt-partition-table", strings.Replace(blocks, `"pttype":"gpt","ptuuid":"`+fixtureIdentity.DiskGUID+`"`, `"pttype":"dos","ptuuid":"`+fixtureIdentity.DiskGUID+`"`, 1), false},
		{"incomplete-table-pair", strings.Replace(blocks, `"pttype":"gpt","ptuuid":"`+fixtureIdentity.DiskGUID+`"`, `"pttype":"gpt","ptuuid":null`, 1), false},
		{"cloned-whole-disk", strings.Replace(blocks, `eeeeeeeeeee5`, `eeeeeeeeeee0`, 1), false},
		{"cloned-partition", strings.Replace(blocks, `eeeeeeeeeee6`, `eeeeeeeeeee4`, 1), false},
		{"partition-collides-with-disk", strings.Replace(blocks, `eeeeeeeeeee6`, `eeeeeeeeeee0`, 1), false},
	} {
		t.Run(test.name, func(t *testing.T) {
			probe := installedFixture(test.blocks, fixtureMountTable)
			if err := validateInstalled(t.Context(), fixtureMounts, fixtureIdentity, probe); (err == nil) != test.valid {
				t.Fatalf("unexpected validation result: %v", err)
			}
		})
	}
}

func TestNewGPTGUIDInventoryCountsDiskAndPartitionIdentities(t *testing.T) {
	const unrelatedDiskGUID = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeee5"
	const unrelatedPartGUID = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeee6"
	blocks := strings.Replace(blocksWithInheritedGPT(), `"maj:min":"8:1","partuuid":`,
		`"maj:min":"8:1","pttype":"gpt","ptuuid":"`+unrelatedDiskGUID+`","partuuid":`, 1)
	for _, test := range []struct {
		name, old, replacement, wantError string
	}{
		{"inherited-ids-are-not-independent", "", "", ""},
		{"other-disk-with-same-ptuuid", unrelatedDiskGUID, fixtureIdentity.DiskGUID, "ambiguous GPT GUID " + fixtureIdentity.DiskGUID + " appears 2 times"},
		{"other-partition-with-same-partuuid", unrelatedPartGUID, fixtureIdentity.CachePARTUUID, "ambiguous GPT GUID " + fixtureIdentity.CachePARTUUID + " appears 2 times"},
	} {
		t.Run(test.name, func(t *testing.T) {
			inventory := strings.ReplaceAll(blocks, test.old, test.replacement)
			devices, err := installedFixture(inventory, "").blockDevices(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			gotError := ""
			if err := verifyUniqueDevices(devices, devices[0]); err != nil {
				gotError = err.Error()
			}
			if gotError != test.wantError {
				t.Fatalf("unexpected GUID validation result: got %q, want %q", gotError, test.wantError)
			}
		})
	}
}

func TestInstalledRegistrationJSON(t *testing.T) {
	identity, err := json.Marshal(fixtureIdentity)
	if err != nil {
		t.Fatal(err)
	}
	const wantIdentity = `{"diskGuid":"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeee0","espPartuuid":"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeee1","cloudPartuuid":"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeee3","cachePartuuid":"aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeee4"}`
	if string(identity) != wantIdentity {
		t.Errorf("identity JSON = %s; want %s", identity, wantIdentity)
	}
	mounts, err := json.Marshal(fixtureMounts)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"esp":"/boot/efi","cloud":"/","cache":"/mnt/cloudos-wincache"}`; string(mounts) != want {
		t.Errorf("mounts JSON = %s; want %s", mounts, want)
	}
}

func TestValidateInstalledRejectsInvalidRegistrationBeforeInspection(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*Mounts, *Identity)
	}{
		{"duplicate-mount", func(mounts *Mounts, _ *Identity) { mounts.Cache = mounts.ESP }},
		{"relative-mount", func(mounts *Mounts, _ *Identity) { mounts.Cache = "cache" }},
		{"unclean-mount", func(mounts *Mounts, _ *Identity) { mounts.Cache = "/mnt/../cache" }},
		{"nul-in-path", func(mounts *Mounts, _ *Identity) { mounts.Cache = "/cache\x00" }},
		{"zero-guid", func(_ *Mounts, identity *Identity) { identity.DiskGUID = "00000000-0000-0000-0000-000000000000" }},
		{"missing-guid", func(_ *Mounts, identity *Identity) { identity.CachePARTUUID = "" }},
		{"duplicate-guid", func(_ *Mounts, identity *Identity) { identity.CachePARTUUID = strings.ToUpper(identity.CloudPARTUUID) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			mounts, identity := fixtureMounts, fixtureIdentity
			test.change(&mounts, &identity)
			if err := validateInstalled(t.Context(), mounts, identity, installedInspector{}); err == nil {
				t.Fatal("accepted invalid registration")
			}
		})
	}
}

func TestValidateInstalledRejectsUnknownDisksAndLayouts(t *testing.T) {
	for _, test := range []struct {
		name, old, replacement string
	}{
		{"non-gpt", `"pttype":"gpt"`, `"pttype":"dos"`},
		{"unexpected-disk-guid", `EEEEEEEEEEE0`, `EEEEEEEEEEE7`},
		{"duplicate-disk-guid", `eeeeeeeeeee5`, `eeeeeeeeeee0`},
		{"duplicate-cache-guid", `eeeeeeeeeee6`, `EEEEEEEEEEE4`},
		{"duplicate-msr-guid", `eeeeeeeeeee6`, `eeeeeeeeeee2`},
		{"removable", `"rm":false`, `"rm":true`},
		{"read-only-disk", `"ro":false`, `"ro":true`},
		{"missing-removable-status", `"rm":false,`, ``},
		{"hotplug", `"hotplug":false`, `"hotplug":true`},
		{"usb-with-rm-zero", `"tran":"nvme"`, `"tran":"usb"`},
		{"unknown-bus", `"tran":"nvme"`, `"tran":null`},
		{"unsupported-sector", `"log-sec":512`, `"log-sec":1024`},
		{"overlap", `"start":26249216`, `"start":26247168`},
		{"clobbers-backup-gpt", `"size":114559025152`, `"size":114560401408`},
		{"past-end", `"size":114559025152`, `"size":180000000000`},
		{"small-root", `"size":12884901888`, `"size":11744051200`},
		{"small-cache", `"size":114559025152`, `"size":93415538688`},
		{"wrong-esp-type", `c12a7328-f81f-11d2-ba4b-00a0c93ec93b`, `ebd0a0a2-b9e5-4433-87c0-68b6b72699c7`},
		{"formatted-msr", `"size":16777216,"fstype":null`, `"size":16777216,"fstype":"vfat"`},
		{"wrong-root-filesystem", `"fstype":"ext4"`, `"fstype":"xfs"`},
		{"wrong-cache-filesystem", `"fstype":"ntfs"`, `"fstype":"exfat"`},
		{"unexpected-cache-guid", `eeeeeeeeeee4`, `eeeeeeeeeee8`},
		{"duplicate-major-minor", `"8:1"`, `"259:4"`},
		{"mapped-cache", `"fstype":"ntfs"}`, `"fstype":"ntfs","children":[{"name":"crypt","type":"crypt","maj:min":"253:1"}]}`},
		{"extra-data-partition", `"fstype":"ntfs"}`, `"fstype":"ntfs"},{"name":"nvme0n1p5","type":"part","maj:min":"259:5","fstype":"ntfs"}`},
		{"split-cache-disk", `"fstype":"ext4"},` + "\n    " + `{"name":"nvme0n1p4"`, `"fstype":"ext4"}]},{"name":"foreign","type":"disk","maj:min":"8:16","children":[{"name":"nvme0n1p4"`},
	} {
		t.Run(test.name, func(t *testing.T) {
			if !strings.Contains(fixtureBlocks, test.old) {
				t.Fatal("test mutation does not match the fixture")
			}
			blocks := strings.Replace(fixtureBlocks, test.old, test.replacement, 1)
			if !json.Valid([]byte(blocks)) {
				t.Fatal("test mutation produced invalid JSON")
			}
			if err := validateInstalled(t.Context(), fixtureMounts, fixtureIdentity, installedFixture(blocks, fixtureMountTable)); err == nil {
				t.Fatal("accepted invalid disk topology")
			}
		})
	}
}

func TestValidateInstalledRejectsMountMismatches(t *testing.T) {
	for _, test := range []struct {
		name, old, replacement string
	}{
		{"non-exact-cache-path", `"/mnt/cloudos-wincache"`, `"/mnt"`},
		{"different-cache-device", `"259:4"`, `"8:1"`},
		{"different-esp-device", `"259:1"`, `"8:1"`},
		{"different-root-device", `"259:3"`, `"8:1"`},
		{"live-overlay", `"fstype":"ext4"`, `"fstype":"overlay"`},
		{"wrong-mounted-esp-filesystem", `"fstype":"vfat"`, `"fstype":"exfat"`},
		{"cache-fuse-without-block-backing", `"fstype":"ntfs3"`, `"fstype":"fuse"`},
		{"cache-fuse-wrong-source", `"source":"/dev/nvme0n1p4","fstype":"ntfs3"`, `"source":"/dev/sda1","fstype":"fuseblk"`},
		{"cache-vfs-read-only", `"rw,nosuid"`, `"ro,nosuid"`},
		{"cache-superblock-read-only", `"rw,uid=0"`, `"ro,uid=0"`},
		{"cache-missing-rw", `"rw,nosuid"`, `"nosuid"`},
		{"cache-forced", `"rw,uid=0"`, `"rw,uid=0,force"`},
		{"cache-conflicting-options", `"rw,nosuid"`, `"rw,nosuid,ro"`},
		{"cache-bind-subdirectory", `"fstype":"ntfs3","fsroot":"/"`, `"fstype":"ntfs3","fsroot":"/CloudOS"`},
		{"cache-overmount", `"/mnt/optional-repo"`, `"/mnt/cloudos-wincache"`},
		{"cache-nested-mount", `"/mnt/optional-repo"`, `"/mnt/cloudos-wincache/CloudOS"`},
		{"esp-nested-mount", `"/mnt/optional-repo"`, `"/boot/efi/EFI"`},
		{"registry-overmount", `"/mnt/optional-repo"`, `"/var/lib/cloudos/userdisk"`},
		{"registry-parent-overmount", `"/mnt/optional-repo"`, `"/var/lib"`},
		{"second-cache-mount", `"8:1"`, `"259:4"`},
		{"mounted-msr", `"8:1"`, `"259:2"`},
		{"mounted-whole-disk", `"8:1"`, `"259:0"`},
	} {
		t.Run(test.name, func(t *testing.T) {
			if !strings.Contains(fixtureMountTable, test.old) {
				t.Fatal("test mutation does not match the fixture")
			}
			mounts := strings.Replace(fixtureMountTable, test.old, test.replacement, 1)
			if err := validateInstalled(t.Context(), fixtureMounts, fixtureIdentity, installedFixture(fixtureBlocks, mounts)); err == nil {
				t.Fatal("accepted mount mismatch")
			}
		})
	}
}

func TestValidateInstalledRejectsUnprovenObservations(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*installedInspector)
	}{
		{"block-inspection-error", func(probe *installedInspector) {
			probe.run = func(context.Context, string, ...string) ([]byte, error) { return nil, errors.New("probe failed") }
		}},
		{"missing-block-array", func(probe *installedInspector) { *probe = installedFixture(`{}`, fixtureMountTable) }},
		{"malformed-mount-json", func(probe *installedInspector) { *probe = installedFixture(fixtureBlocks, `{"filesystems":`) }},
		{"virtual-nvme", func(probe *installedInspector) {
			probe.block = func(string, bool) (blockLocation, error) {
				return blockLocation{path: "/sys/devices/virtual/nvme-fabrics/ctl/nvme0/nvme0n1"}, nil
			}
		}},
		{"different-kernel-parent", func(probe *installedInspector) {
			original := probe.block
			probe.block = func(number string, partition bool) (blockLocation, error) {
				if number == "259:4" {
					return blockLocation{path: "/sys/devices/pci0000:00/other/nvme1n1/nvme1n1p4", partition: 4}, nil
				}
				return original(number, partition)
			}
		}},
		{"nested-table-with-inherited-id", func(probe *installedInspector) {
			*probe = installedFixture(blocksWithInheritedGPT(), fixtureMountTable)
			probe.partition = func(_ context.Context, part blockDevice) error {
				if part.Number == "259:4" {
					return errors.New("partition contains an independent partition table")
				}
				return nil
			}
		}},
		{"hidden-mount", func(probe *installedInspector) {
			probe.mountID = func(string) (uint64, error) { return 99, nil }
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			probe := installedFixture(fixtureBlocks, fixtureMountTable)
			test.change(&probe)
			if err := validateInstalled(t.Context(), fixtureMounts, fixtureIdentity, probe); err == nil {
				t.Fatal("accepted unproven observation")
			}
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := validateInstalled(ctx, fixtureMounts, fixtureIdentity, installedInspector{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled validation: %v", err)
	}
}

func TestValidateInstalledRejectsSecondUserspaceCacheMount(t *testing.T) {
	table := strings.Replace(fixtureMountTable, `"source":"/dev/sda1","fstype":"ext4"`,
		`"source":"/dev/disk/by-partuuid/`+fixtureIdentity.CachePARTUUID+`","fstype":"fuseblk"`, 1)
	table = strings.Replace(table, `"maj:min":"8:1"`, `"maj:min":"0:58"`, 1)
	if err := validateInstalled(t.Context(), fixtureMounts, fixtureIdentity, installedFixture(fixtureBlocks, table)); err == nil {
		t.Fatal("accepted a second mount of the cache using a block-device alias")
	}
}
