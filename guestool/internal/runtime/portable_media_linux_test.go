package runtime

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestPortableLinuxRequiresDeviceGenerationAndExcludesManagedDisks(t *testing.T) {
	const volume = `{"name":"sdb1","type":"part","maj:min":"8:17","size":8192,"fstype":"ntfs","uuid":"volume"}`
	base := `{"name":"sdb","type":"disk","rm":0,"tran":"usb","maj:min":"8:16","ptuuid":"system-guid","children":[` + volume
	wrap := func(sibling string) string { return `{"blockdevices":[` + base + sibling + `]}]}` }
	probe := useImportMediaProbe(t, wrap(""))
	ctx := t.Context()
	first, err := ListImportMedia(ctx)
	if err != nil || len(first) != 1 {
		t.Fatalf("USB hard drive with RM=0 was not discovered: %v, %v", first, err)
	}
	if _, err := resolvePortableMediaDevice(ctx, first[0].ID); err == nil {
		t.Fatal("portable volume accepted an unverified disk generation")
	}
	if listed, err := ListPortableDevices(ctx); err != nil || len(listed) != 0 {
		t.Fatalf("GUI listed a volume without a generation: %v, %v", listed, err)
	}
	probe.sequences["/sys/dev/block/8:16/diskseq"] = "9"
	devices, err := ListImportMedia(ctx)
	if err != nil || len(devices) != 1 {
		t.Fatalf("generation-bound USB volume not discovered: %v, %v", devices, err)
	}
	if _, err := resolvePortableMediaDevice(ctx, devices[0].ID); err != nil {
		t.Fatalf("valid portable volume: %v", err)
	}
	if listed, err := ListPortableDevices(ctx); err != nil || len(listed) != 1 || listed[0] != devices[0] {
		t.Fatalf("GUI listing diverged from resolution: %v, %v", listed, err)
	}
	for _, metadata := range []string{`"label":"WINCACHE"`, `"label":"cloudosdata"`, `"mountpoint":"/mnt/cloudos-wincache"`, `"label":"CLOUDOS"`} {
		probe.output = wrap(`,{"name":"sdb4","type":"part","maj:min":"8:20","size":8192,"fstype":"ntfs",` + metadata + `}`)
		if _, err := resolvePortableMediaDevice(ctx, devices[0].ID); err == nil {
			t.Errorf("sibling of a protected system or personal volume was accepted: %s", metadata)
		}
		if listed, err := ListPortableDevices(ctx); err != nil || len(listed) != 0 {
			t.Errorf("GUI listed protected volume %s: %v, %v", metadata, listed, err)
		}
	}
	probe.output = wrap("")
	probe.sequences["/sys/dev/block/8:16/diskseq"] = "10"
	if _, err := resolvePortableMediaDevice(ctx, devices[0].ID); err == nil {
		t.Fatal("replacement drive retained the original device ID")
	}
}

func TestPortableLinuxValidatesWritableMountIdentity(t *testing.T) {
	device := ImportMediaDevice{Path: "/dev/sdb1", MajorMinor: "8:17", Filesystem: "ext4"}
	const mountID, source, target = "63", "/proc/42/fd/3", "/run/private/volume"
	const line = `63 25 8:17 / /run/private/volume rw,nosuid,nodev,noexec - ext4 /proc/42/fd/3 rw`
	for _, test := range []struct{ from, to string }{
		{"", ""},
		{"63 25", "64 25"},
		{" 8:17 ", " 8:18 "},
		{" / ", " /outside "},
		{"/run/private/volume", "/run/private/other"},
		{"rw,nosuid", "ro,nosuid"},
		{"nodev,", ""},
		{" ext4 ", " vfat "},
		{"/proc/42/fd/3", "/dev/sda1"},
		{"/fd/3 rw", "/fd/3 ro"},
	} {
		mount, err := parseImportMediaMountInfo(strings.Replace(line, test.from, test.to, 1))
		if err != nil {
			t.Fatal(err)
		}
		if want := test.from == ""; matchesPortableWriteMount(mount, device, mountID, source, target) != want {
			t.Errorf("writable identity for %+v must be %t", mount, want)
		}
	}
	ntfs := device
	ntfs.Filesystem = "ntfs"
	mount, err := parseImportMediaMountInfo(`63 25 0:48 / /run/private/volume rw,nosuid,nodev,noexec - fuseblk /dev/sdb1 rw,user_id=0`)
	if err != nil || !matchesPortableWriteMount(mount, ntfs, mountID, source, target) {
		t.Fatalf("known NTFS mount not recognized: %+v, %v", mount, err)
	}
}

func TestPortableLinuxNTFSVolumeFlagsFailClosed(t *testing.T) {
	for _, test := range []struct {
		value string
		clean bool
	}{
		{"Volume Flags: 0x0000\nVolume Version: 3.1\n", true},
		{"Volume Flags: 0x0001 DIRTY\n", false},
		{"Volume Flags: 0x0001\n", false},
		{"Volume Flags: 0x0002 RESIZE_LOG_FILE\n", false},
		{"Volume Flags: 0x0000\nVolume Flags: 0x0001\n", false},
		{"Volume Flags: 0x8000\n", false},
		{"Volume Flags: 0x0000 DIRTY\n", false},
		{"Volume Flags: 0000\n", false},
		{"", false},
	} {
		if clean := checkPortableNTFSFlags(test.value) == nil; clean != test.clean {
			t.Errorf("NTFS metadata %q accepted = %t, want %t", test.value, clean, test.clean)
		}
	}
}

func TestPortableLinuxPinnedPathWorksForSubprocessAndNoReplace(t *testing.T) {
	root, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	dir := linuxImportMediaSourcePath(root)
	source, destination := filepath.Join(dir, "stage"), filepath.Join(dir, testPortableName)
	if err := os.WriteFile(source, []byte("payload"), 0600); err != nil {
		t.Fatal(err)
	}
	command := exec.CommandContext(t.Context(), "/bin/cat", source)
	if output, err := command.Output(); err != nil || string(output) != "payload" {
		t.Fatalf("subprocess could not read pinned file: %q, %v", output, err)
	}
	if err := os.WriteFile(destination, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := publishPortableLinux(source, destination); !errors.Is(err, os.ErrExist) {
		t.Fatalf("no-replace publish returned %v", err)
	}
	if data, err := os.ReadFile(destination); err != nil || string(data) != "original" {
		t.Fatalf("destination changed: %q, %v", data, err)
	}
	if err := os.Remove(destination); err != nil {
		t.Fatal(err)
	}
	if err := publishPortableLinux(source, destination); err != nil {
		t.Fatal(err)
	}
}

func TestPortableLinuxReadRejectsSymlinksAndNonFiles(t *testing.T) {
	root := t.TempDir()
	for name, create := range map[string]func(string) error{
		"link.cloudos.qcow2":   func(path string) error { return os.Symlink("/etc/passwd", path) },
		"fifo.cloudos.qcow2":   func(path string) error { return syscall.Mkfifo(path, 0600) },
		"folder.cloudos.qcow2": func(path string) error { return os.Mkdir(path, 0700) },
	} {
		if err := create(filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	file, err := os.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	mountID, err := linuxImportMediaMountID(file)
	if err != nil {
		t.Fatal(err)
	}
	volume := &linuxImportMediaVolume{root: file, mountID: mountID}
	if items, err := listPortableVolume(t.Context(), volume); err != nil || len(items) != 0 {
		t.Fatalf("unsafe files listed: %v, %v", items, err)
	}
	for _, name := range []string{"link.cloudos.qcow2", "fifo.cloudos.qcow2", "folder.cloudos.qcow2"} {
		if err := usePortableInput(t.Context(), volume, name, func(io.ReaderAt, int64) error {
			t.Fatalf("callback received unsafe file %s", name)
			return nil
		}); err == nil {
			t.Errorf("unsafe file %s accepted", name)
		}
	}
}
