package disklayout

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"unsafe"
)

func TestExpansionLoopPartitionRereadAndRestart(t *testing.T) {
	if os.Getenv("CLOUDOS_TEST_DISKLESS_LOOP") != "1" {
		t.Skip("requires the isolated diskless loop guest")
	}
	dir := t.TempDir()
	requireExpansionLoopGuest(t, dir)
	ctx := context.Background()
	plan, err := PreviewWithSectorSize(128_000_000_000, 12, 512)
	if err != nil {
		t.Fatal(err)
	}
	plan.Partitions[3].SizeBytes -= 4 * gib
	cache := plan.Partitions[3]
	ids := newGPTIDs()
	original := filepath.Join(dir, "source.raw")
	source, err := os.OpenFile(original, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	if err := source.Truncate(int64(plan.TotalBytes)); err != nil {
		t.Fatal(err)
	}
	if err := writeGPT(source, plan, 512, ids); err != nil {
		t.Fatal(err)
	}
	volume, err := os.OpenFile(filepath.Join(dir, "fixture.ntfs"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer volume.Close()
	if err := volume.Truncate(int64(cache.SizeBytes)); err != nil {
		t.Fatal(err)
	}
	fixtureTool := func(tool string, args ...string) {
		t.Helper()
		if data, err := exec.Command(tool, args...).CombinedOutput(); err != nil {
			t.Fatalf("%s: %v: %s", tool, err, data)
		}
	}
	fixtureTool("/usr/sbin/mkntfs", "--force", "--quick", "--sector-size", "512", volume.Name())
	marker := []byte("CloudOS offline WINCACHE loop fixture\x00\xff\n")
	markerPath := filepath.Join(dir, "marker.fixture")
	if err := os.WriteFile(markerPath, marker, 0600); err != nil {
		t.Fatal(err)
	}
	fixtureTool("/usr/sbin/ntfscp", volume.Name(), markerPath, "/sentinel.txt")
	if err := copySparseExpansionFile(ctx, source, volume, int64(cache.OffsetBytes), 0, int64(cache.SizeBytes)); err != nil {
		t.Fatal(err)
	}
	if err := source.Sync(); err != nil {
		t.Fatal(err)
	}
	before := filepath.Join(dir, "before")
	request := RawExpandRequest{Source: original, Workspace: before, SectorBytes: 512, AddGiB: 2}
	layout, expected, err := inspectRawExpansion(source, plan.TotalBytes, request)
	if err != nil {
		t.Fatal(err)
	}
	var interruptedLoop *expansionLoopFixture
	interrupt := errors.New("QA interruption before NTFS resize")
	_, err = rehearseRawExpansion(ctx, request, func(ctx context.Context, current *os.File, size uint64, dryRun bool) error {
		if dryRun {
			interruptedLoop = attachExpansionLoop(t, filepath.Join(before, rawStagedDiskName))
			t.Cleanup(interruptedLoop.close)
			interruptedLoop.checkPartition(layout.partitions[3].start, cache.SizeBytes)
			interruptedLoop.checkMarker(dir, marker)
			return runRawNTFSResize(ctx, current, size, true)
		}
		interruptedLoop.checkPartition(layout.partitions[3].start, cache.SizeBytes)
		interruptedLoop.reread()
		interruptedLoop.checkPartition(layout.partitions[3].start, expected.ProposedPartitionBytes)
		if _, err := os.Stat(filepath.Join(before, "10-gpt.json")); err != nil {
			t.Fatalf("no durable GPT checkpoint at interruption: %v", err)
		}
		return interrupt
	})
	if !errors.Is(err, interrupt) {
		t.Fatalf("expected injected interruption: %v", err)
	}
	interruptedLoop.close()
	for _, name := range []string{rawExpandedName, "20-ntfs.json", "30-verified.json"} {
		if _, err := os.Lstat(filepath.Join(before, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("failure published %q: %v", name, err)
		}
	}
	originalLayout, err := readExpansionGPT(source, plan.TotalBytes, 512, ids.Identity)
	if err != nil || originalLayout != layout {
		t.Fatalf("source GPT changed: %+v, %v", originalLayout, err)
	}
	request.Workspace = filepath.Join(dir, "retry")
	result, err := RehearseRawExpansion(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	if result.ExpandedVolumeBytes <= expected.CurrentVolumeBytes || result.Preview.VolumeSerial != expected.VolumeSerial {
		t.Fatalf("unexpected recovered result: %+v", result)
	}
	expandedLoop := attachExpansionLoop(t, result.Output)
	t.Cleanup(expandedLoop.close)
	expandedLoop.checkPartition(layout.partitions[3].start, expected.ProposedPartitionBytes)
	expandedLoop.checkMarker(dir, marker)
	expandedLoop.close()
	t.Logf("BLKRRPART P4 bytes %d -> %d; interrupted after GPT, replayed from source, verified NTFS marker %q", cache.SizeBytes, expected.ProposedPartitionBytes, bytes.TrimSpace(marker))
}

func readExpansionSysfsUint(name string) (uint64, error) {
	data, err := os.ReadFile(name)
	if err != nil {
		return 0, err
	}
	return strconv.ParseUint(string(bytes.TrimSpace(data)), 10, 64)
}

func requireExpansionLoopGuest(t *testing.T, directory string) {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Fatal("the diskless fixture requires root inside its guest")
	}
	bootArgs, err := os.ReadFile("/proc/cmdline")
	if err != nil || !strings.Contains(" "+strings.TrimSpace(string(bootArgs))+" ", " rdinit=/expand-loop-init ") {
		t.Fatal("refusing to run outside the dedicated diskless initramfs")
	}
	devices, err := os.ReadDir("/sys/block")
	if err != nil {
		t.Fatal(err)
	}
	for _, device := range devices {
		if strings.HasPrefix(device.Name(), "loop") || strings.HasPrefix(device.Name(), "ram") || device.Name() == "sr0" {
			continue
		}
		t.Fatalf("diskless fixture has an unexpected block device: %s", device.Name())
	}
	var fs syscall.Statfs_t
	if err := syscall.Statfs(directory, &fs); err != nil || fs.Type != 0x01021994 {
		t.Fatalf("fixture storage must be tmpfs: %v", err)
	}
}

type expansionLoopFixture struct {
	t    *testing.T
	disk *os.File
	name string
}

func attachExpansionLoop(t *testing.T, image string) *expansionLoopFixture {
	t.Helper()
	requireExpansionLoopGuest(t, filepath.Dir(image))
	backing, err := os.OpenFile(image, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer backing.Close()
	info, err := backing.Stat()
	if err != nil || !info.Mode().IsRegular() {
		t.Fatalf("loop backing is not a regular fixture: %v", err)
	}
	control, err := os.OpenFile("/dev/loop-control", os.O_RDWR|syscall.O_NOFOLLOW, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer control.Close()
	const loopGetFree = 0x4c82
	ordinal, _, errno := syscall.Syscall(syscall.SYS_IOCTL, control.Fd(), loopGetFree, 0)
	if errno != 0 || ordinal > 255 {
		t.Fatalf("allocate a fresh loop index: %v (%d)", errno, ordinal)
	}
	name := fmt.Sprintf("loop%d", ordinal)
	disk, err := os.OpenFile("/dev/"+name, os.O_RDWR|syscall.O_NOFOLLOW, 0)
	if err != nil {
		t.Fatal(err)
	}
	var stat syscall.Stat_t
	if err := syscall.Fstat(int(disk.Fd()), &stat); err != nil || stat.Mode&syscall.S_IFMT != syscall.S_IFBLK || linuxDeviceNumber(uint64(stat.Rdev)) != fmt.Sprintf("7:%d", ordinal) {
		disk.Close()
		t.Fatalf("allocated node is not the requested loop disk: %v", err)
	}
	var config [304]byte
	binary.LittleEndian.PutUint32(config[0:], uint32(backing.Fd()))
	binary.LittleEndian.PutUint32(config[4:], 512)
	const readOnlyAutoClearPartitionScan = 1 | 4 | 8
	binary.LittleEndian.PutUint32(config[60:], readOnlyAutoClearPartitionScan)
	const loopConfigure = 0x4c0a
	if err := blockIOCTL(disk, loopConfigure, unsafe.Pointer(&config[0])); err != nil {
		disk.Close()
		t.Fatalf("configure owned read-only loop: %v", err)
	}
	fixture := &expansionLoopFixture{t: t, disk: disk, name: name}
	t.Cleanup(fixture.close)
	const loopGetStatus64 = 0x4c05
	var status [232]byte
	backingStat := info.Sys().(*syscall.Stat_t)
	if err := blockIOCTL(disk, loopGetStatus64, unsafe.Pointer(&status[0])); err != nil || binary.LittleEndian.Uint64(status[0:]) != uint64(backingStat.Dev) || binary.LittleEndian.Uint64(status[8:]) != backingStat.Ino || binary.LittleEndian.Uint32(status[52:])&readOnlyAutoClearPartitionScan != readOnlyAutoClearPartitionScan {
		t.Fatalf("kernel loop backing is not the owned fixture: %v", err)
	}
	return fixture
}

func (fixture *expansionLoopFixture) close() {
	if fixture.disk != nil {
		if err := fixture.disk.Close(); err != nil {
			fixture.t.Errorf("release fixture loop: %v", err)
		}
		fixture.disk = nil
	}
}

func (fixture *expansionLoopFixture) reread() {
	fixture.t.Helper()
	if err := blockIOCTL(fixture.disk, blkReadPartitions, nil); err != nil {
		fixture.t.Fatalf("BLKRRPART on owned read-only fixture loop: %v", err)
	}
}

func (fixture *expansionLoopFixture) checkPartition(start, size uint64) {
	fixture.t.Helper()
	root := "/sys/block/" + fixture.name + "/" + fixture.name + "p4"
	for file, expected := range map[string]uint64{"partition": 4, "start": start, "size": size / 512} {
		actual, err := readExpansionSysfsUint(filepath.Join(root, file))
		if err != nil || actual != expected {
			fixture.t.Fatalf("kernel P4 %s = %d, want %d: %v", file, actual, expected, err)
		}
	}
	partition, err := os.Open("/dev/" + fixture.name + "p4")
	if err != nil {
		fixture.t.Fatal(err)
	}
	defer partition.Close()
	var actual uint64
	if err := blockIOCTL(partition, blkSize64, unsafe.Pointer(&actual)); err != nil || actual != size {
		fixture.t.Fatalf("kernel P4 BLKGETSIZE64 = %d, want %d: %v", actual, size, err)
	}
}

func (fixture *expansionLoopFixture) checkMarker(directory string, marker []byte) {
	fixture.t.Helper()
	mountpoint, err := os.MkdirTemp(directory, "mount-")
	if err != nil {
		fixture.t.Fatal(err)
	}
	const flags = syscall.MS_RDONLY | syscall.MS_NODEV | syscall.MS_NOSUID | syscall.MS_NOEXEC
	partition := "/dev/" + fixture.name + "p4"
	if err := syscall.Mount(partition, mountpoint, "ntfs3", flags, ""); err != nil {
		fixture.t.Fatalf("read-only ntfs3 mount of %s: %v", partition, err)
	}
	defer func() {
		if err := syscall.Unmount(mountpoint, 0); err != nil {
			fixture.t.Errorf("unmount fixture NTFS: %v", err)
		}
	}()
	data, err := os.ReadFile(filepath.Join(mountpoint, "sentinel.txt"))
	if err != nil || !bytes.Equal(data, marker) {
		fixture.t.Fatalf("mounted NTFS marker = %q: %v", data, err)
	}
}
