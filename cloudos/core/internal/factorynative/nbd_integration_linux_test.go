package factorynative

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestWithReadOnlyNBDKernel(t *testing.T) {
	if os.Getenv("CLOUDOS_TEST_KERNEL_NBD") != "1" {
		t.Skip("requires a dedicated Linux VM with a preloaded singleton NBD module (nbds_max=1 max_part=0)")
	}
	if os.Geteuid() != 0 {
		t.Fatal("kernel NBD fixture requires root")
	}
	part := blockPartition{path: "/dev/nbd0", sys: "/sys/block/nbd0"}
	var err error
	part.dev, err = readText(part.sys + "/dev")
	if err != nil {
		t.Fatal(err)
	}
	pattern := make([]byte, 12*mib)
	for offset := 0; offset < len(pattern); offset += 8 {
		binary.LittleEndian.PutUint64(pattern[offset:], uint64(offset/8)*0x9e3779b97f4a7c15^0xbce9c23c1c98e967)
	}
	for _, sector := range []uint64{512, 4096} {
		t.Run(fmt.Sprintf("sector_%d", sector), func(t *testing.T) {
			if err := requireIdleKernelNBDFixture(part); err != nil {
				t.Fatalf("refusing to attach fixture: %v", err)
			}
			t.Logf("verified idle %s (%s): zero capacity, no pid, holders, mounts or open descriptors", part.path, part.dev)
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			view := io.NewSectionReader(bytes.NewReader(pattern), 0, int64(len(pattern)))
			err := withReadOnlyNBD(ctx, view, sector, func(path string) error {
				if path != part.path {
					return fmt.Errorf("expected dedicated NBD %s, got %s", part.path, path)
				}
				for name, want := range map[string]string{
					"size":                     strconv.Itoa(len(pattern) / 512),
					"ro":                       "1",
					"queue/logical_block_size": strconv.FormatUint(sector, 10),
				} {
					if got, err := readText(part.sys + "/" + name); err != nil || got != want {
						return fmt.Errorf("NBD %s: got %q, want %q: %v", name, got, want, err)
					}
				}
				file, err := openBlock(path, part.dev, 0)
				if err != nil {
					return err
				}
				defer file.Close()
				buffer := make([]byte, 256<<10)
				for offset := 0; offset < len(pattern); offset += len(buffer) {
					if _, err := file.ReadAt(buffer, int64(offset)); err != nil {
						return fmt.Errorf("kernel read at %#x: %w", offset, err)
					}
					if !bytes.Equal(buffer, pattern[offset:offset+len(buffer)]) {
						return fmt.Errorf("kernel read at %#x differs from fixture", offset)
					}
				}
				if count, err := file.ReadAt(buffer[:1], int64(len(pattern))); count != 0 || err != io.EOF {
					return fmt.Errorf("read past exact NBD capacity: %d bytes, %v", count, err)
				}
				t.Logf("kernel returned all %d fixture bytes with read-only %d-byte sectors", len(pattern), sector)
				return nil
			})
			teardownErr := requireIdleKernelNBDFixture(part)
			if teardownErr == nil {
				t.Logf("teardown verified: %s is idle again", part.path)
			} else {
				teardownErr = fmt.Errorf("NBD teardown: %w", teardownErr)
			}
			if err := errors.Join(err, teardownErr); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestReadOnlyNBDImmediateNTFSProbe(t *testing.T) {
	if os.Getenv("CLOUDOS_TEST_KERNEL_NBD") != "1" {
		t.Skip("requires a dedicated idle kernel NBD fixture")
	}
	path := filepath.Join(t.TempDir(), "fixture.ntfs")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	const size = 64 << 20
	if err := file.Truncate(size); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "/usr/sbin/mkntfs", "-F", "-Q", "-s", "512", "-L", "RELEASE", path).CombinedOutput(); err != nil {
		t.Fatalf("format temporary regular file: %v: %s", err, out)
	}
	part := blockPartition{path: "/dev/nbd0", sys: "/sys/block/nbd0"}
	part.dev, err = readText(part.sys + "/dev")
	if err != nil {
		t.Fatal(err)
	}
	if err := requireIdleKernelNBDFixture(part); err != nil {
		t.Fatal(err)
	}
	for cycle := 0; cycle < 30; cycle++ {
		err := withReadOnlyNBD(ctx, io.NewSectionReader(file, 0, size), 512, func(device string) error {
			return probeFS(ctx, device, "ntfs", "RELEASE")
		})
		if err != nil {
			t.Fatalf("cycle %d: %v", cycle, err)
		}
	}
	if err := requireIdleKernelNBDFixture(part); err != nil {
		t.Fatal(err)
	}
}

func TestNBDReleaseRequiresBothZeroSizeAndAbsentOwner(t *testing.T) {
	sys := t.TempDir()
	size := filepath.Join(sys, "size")
	pid := filepath.Join(sys, "pid")
	if err := os.WriteFile(size, []byte("128\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pid, []byte("99\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, stage := range []string{"nonzero", "still-owned", "released"} {
		if stage == "still-owned" {
			if err := os.WriteFile(size, []byte("0\n"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		if stage == "released" {
			if err := os.Remove(pid); err != nil {
				t.Fatal(err)
			}
		}
		err := waitNBDRelease(sys, 5*time.Millisecond)
		if (err == nil) != (stage == "released") {
			t.Fatalf("%s: %v", stage, err)
		}
	}
}

func requireIdleKernelNBDFixture(part blockPartition) error {
	slots, err := filepath.Glob("/sys/block/nbd*")
	if err != nil || len(slots) != 1 || slots[0] != part.sys {
		return fmt.Errorf("expected exactly one preloaded NBD slot: %v: %v", slots, err)
	}
	if sys, err := filepath.EvalSymlinks(part.sys); err != nil || sys != "/sys/devices/virtual/block/nbd0" {
		return fmt.Errorf("fixture slot is not virtual NBD: %q: %v", sys, err)
	}
	info, err := os.Lstat(part.path)
	stat, ok := deviceStat(info)
	if err != nil || !ok || linuxDevice(uint64(stat.Rdev)) != part.dev {
		return fmt.Errorf("fixture node is not NBD device %s: %v", part.dev, err)
	}
	if size, err := readText(part.sys + "/size"); err != nil || size != "0" {
		return fmt.Errorf("NBD is not empty: size %q: %v", size, err)
	}
	if _, err := os.Stat(part.sys + "/pid"); !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("cannot establish NBD has no driver pid: %v", err)
	}
	if holders, err := os.ReadDir(part.sys + "/holders"); err != nil || len(holders) != 0 {
		return fmt.Errorf("cannot establish NBD has no holders: %v: %v", holders, err)
	}
	if children, err := filepath.Glob(part.sys + "/nbd0p*"); err != nil || len(children) != 0 {
		return fmt.Errorf("cannot establish NBD has no partitions: %v: %v", children, err)
	}
	processes, err := os.ReadDir("/proc")
	if err != nil {
		return err
	}
	for _, process := range processes {
		if _, err := strconv.Atoi(process.Name()); !process.IsDir() || err != nil {
			continue
		}
		proc := filepath.Join("/proc", process.Name())
		mounts, err := os.ReadFile(proc + "/mountinfo")
		if err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ESRCH) {
			return err
		}
		for _, line := range strings.Split(string(mounts), "\n") {
			front, back, _ := strings.Cut(line, " - ")
			fields, mounted := strings.Fields(front), strings.Fields(back)
			if len(fields) > 2 && fields[2] == part.dev || len(mounted) > 1 && mounted[1] == part.path {
				return fmt.Errorf("fixture NBD is mounted in %s", proc)
			}
		}
		descriptors, err := os.ReadDir(proc + "/fd")
		if err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ESRCH) {
			return err
		}
		for _, descriptor := range descriptors {
			info, err := os.Stat(filepath.Join(proc, "fd", descriptor.Name()))
			if err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ESRCH) {
				return err
			}
			if stat, ok := deviceStat(info); ok && linuxDevice(uint64(stat.Rdev)) == part.dev {
				return fmt.Errorf("fixture NBD is open in %s", proc)
			}
		}
	}
	return nil
}
