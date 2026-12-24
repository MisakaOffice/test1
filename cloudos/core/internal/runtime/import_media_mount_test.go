package runtime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestImportMediaMountOptions(t *testing.T) {
	for filesystem, want := range map[string]string{
		"vfat":  "utf8",
		"exfat": "iocharset=utf8",
		"ext2":  "",
		"ext3":  "noload",
		"ext4":  "noload",
		"ntfs":  "norecover",
	} {
		spec, err := importMediaSpec(filesystem)
		if err != nil || spec.filesystem != filesystem || spec.data != want {
			t.Errorf("%s = %+v, %v; want FS options %q", filesystem, spec, err, want)
		}
		if filesystem == "ntfs" {
			wantArgs := []string{"-o", "ro,nosuid,nodev,noexec,norecover", "/proc/42/fd/3", "/run/private/volume"}
			if args := spec.ntfsArguments("/proc/42/fd/3", "/run/private/volume"); !slices.Equal(args, wantArgs) {
				t.Errorf("ntfs-3g arguments = %q; want %q", args, wantArgs)
			}
		}
	}
	for _, unsafeType := range []string{"", "auto", "ntfs3", "btrfs", "ext4,rw", "ext4 "} {
		if _, err := importMediaSpec(unsafeType); err == nil {
			t.Errorf("accepted unsupported filesystem %q", unsafeType)
		}
	}
}

type importMediaTestVolume struct {
	importMediaVolume
	closed bool
}

func (volume *importMediaTestVolume) Close() error {
	volume.closed = true
	return nil
}

func TestImportMediaMountLifecycle(t *testing.T) {
	device := ImportMediaDevice{Path: "/dev/mock1", MajorMinor: "8:17", Filesystem: "ext4"}
	stageFailed := errors.New("stage failed")
	removed := errors.New("device removed")
	for _, test := range []struct {
		name        string
		failAt      string
		wantErr     error
		wantEvents  []string
		wantResolve int
	}{
		{"success", "", nil, []string{"attach", "open", "consume", "detach"}, 3},
		{"existing writable mount", "existing", stageFailed, nil, 1},
		{"unplugged before mount", "unplugBefore", removed, nil, 2},
		{"replacement number before mount", "changed", nil, nil, 2},
		{"partial mount failure", "attach", stageFailed, []string{"attach", "detach"}, 2},
		{"cancelled during mount", "cancelAttach", context.Canceled, []string{"attach", "detach"}, 2},
		{"untrusted mount", "open", stageFailed, []string{"attach", "open", "detach"}, 2},
		{"unplugged during mount", "unplugAfter", removed, []string{"attach", "open", "detach"}, 3},
		{"failed consumer", "consume", stageFailed, []string{"attach", "open", "consume", "detach"}, 3},
		{"cancelled during consumer", "cancelConsume", context.Canceled, []string{"attach", "open", "consume", "detach"}, 3},
		{"panicking consumer", "panic", nil, []string{"attach", "open", "consume", "detach"}, 3},
		{"detach failure", "detach", stageFailed, []string{"attach", "open", "consume", "detach"}, 3},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			temp := t.TempDir()
			volume := &importMediaTestVolume{}
			pinned, err := os.CreateTemp(temp, "test-source-")
			if err != nil {
				t.Fatal(err)
			}
			defer pinned.Close()
			calls := 0
			var events []string
			var mountpoint string
			ops := importMediaMountOps{
				resolve: func(ctx context.Context, id string) (ImportMediaDevice, error) {
					if id != "fixture" {
						t.Errorf("unexpected ID %q", id)
					}
					calls++
					selected := device
					switch {
					case test.failAt == "unplugBefore" && calls == 2, test.failAt == "unplugAfter" && calls == 3:
						return ImportMediaDevice{}, removed
					case test.failAt == "changed" && calls == 2:
						selected.MajorMinor = "8:18"
					}
					return selected, nil
				},
				pin: func(selected ImportMediaDevice) (*os.File, error) {
					if selected != device {
						t.Errorf("unexpected selected volume: %+v", selected)
					}
					return pinned, nil
				},
				checkExisting: func(ImportMediaDevice) error {
					if test.failAt == "existing" {
						return stageFailed
					}
					return nil
				},
				attach: func(_ context.Context, spec importMediaMountSpec, source *os.File, target string) error {
					events = append(events, "attach")
					mountpoint = target
					if source != pinned || filepath.Dir(filepath.Dir(target)) != temp || spec.filesystem != "ext4" || spec.data != "noload" {
						t.Errorf("unexpected attach spec %+v / %q", spec, target)
					}
					if info, err := os.Stat(target); err != nil || !info.IsDir() {
						t.Fatalf("missing private mount directory: %v", err)
					}
					if test.failAt == "cancelAttach" {
						cancel()
					}
					if test.failAt == "attach" {
						return stageFailed
					}
					return nil
				},
				openVolume: func(spec importMediaMountSpec, selected ImportMediaDevice, source *os.File, target string) (importMediaVolume, error) {
					events = append(events, "open")
					if source != pinned || selected != device || target != mountpoint {
						t.Errorf("mount verification was given different inputs")
					}
					if test.failAt == "open" {
						return nil, stageFailed
					}
					return volume, nil
				},
				detach: func(target string) error {
					events = append(events, "detach")
					if target != mountpoint || target == device.Path || target == temp {
						t.Errorf("unsafe unmount target %q", target)
					}
					if slices.Contains(events, "open") && test.failAt != "open" && !volume.closed {
						t.Error("unmounted before closing open volume")
					}
					if test.failAt == "detach" {
						return stageFailed
					}
					return nil
				},
			}
			panicked := false
			func() {
				defer func() { panicked = recover() != nil }()
				err = runImportMediaMount(ctx, "fixture", temp, ops, func(open importMediaVolume) error {
					events = append(events, "consume")
					if open != volume || volume.closed {
						t.Error("consumer did not get open volume")
					}
					switch test.failAt {
					case "consume":
						return stageFailed
					case "cancelConsume":
						cancel()
					case "panic":
						panic(stageFailed)
					}
					return nil
				})
			}()
			if test.failAt == "changed" {
				if err == nil {
					t.Error("accepted changed major:minor for the same device ID")
				}
			} else if !errors.Is(err, test.wantErr) || panicked != (test.failAt == "panic") {
				t.Errorf("error = %v, panicked = %t; want error %v", err, panicked, test.wantErr)
			}
			if calls != test.wantResolve || !slices.Equal(events, test.wantEvents) {
				t.Errorf("resolve calls = %d, events = %v; want %d, %v", calls, events, test.wantResolve, test.wantEvents)
			}
			if err := pinned.Close(); !errors.Is(err, os.ErrClosed) {
				t.Errorf("pinned device leaked: %v", err)
			}
			contents, err := os.ReadDir(temp)
			wantCount := 1
			if test.failAt == "detach" {
				wantCount++
			}
			if err != nil || len(contents) != wantCount {
				t.Errorf("temporary parent contents = %v, %v; want %d entries", contents, err, wantCount)
			}
		})
	}
}

func TestImportMediaMountInfoVerifiesTheNewMount(t *testing.T) {
	const mountpoint = "/run/private/卷 空格/volume"
	const source = "/proc/123/fd/4"
	device := ImportMediaDevice{Path: "/dev/sdb1", MajorMinor: "8:17", Filesystem: "ext4"}
	ext4, err := importMediaSpec("ext4")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name string
		line string
		pass bool
	}{
		{"checked", `63 25 8:17 / /run/private/卷\040空格/volume ro,nosuid,nodev,noexec shared:1 - ext4 /proc/123/fd/4 ro`, true},
		{"different mountpoint", `63 25 8:17 / /run/original ro,nosuid,nodev,noexec - ext4 /proc/123/fd/4 ro`, false},
		{"different source", `63 25 8:17 / /run/private/卷\040空格/volume ro,nosuid,nodev,noexec - ext4 /dev/sda1 ro`, false},
		{"different number", `63 25 8:18 / /run/private/卷\040空格/volume ro,nosuid,nodev,noexec - ext4 /proc/123/fd/4 ro`, false},
		{"writable mount", `63 25 8:17 / /run/private/卷\040空格/volume rw,nosuid,nodev,noexec - ext4 /proc/123/fd/4 rw`, false},
		{"writable filesystem", `63 25 8:17 / /run/private/卷\040空格/volume ro,nosuid,nodev,noexec - ext4 /proc/123/fd/4 rw`, false},
		{"missing nodev", `63 25 8:17 / /run/private/卷\040空格/volume ro,nosuid,noexec - ext4 /proc/123/fd/4 ro`, false},
		{"bind of subdirectory", `63 25 8:17 /sub /run/private/卷\040空格/volume ro,nosuid,nodev,noexec - ext4 /proc/123/fd/4 ro`, false},
		{"wrong filesystem", `63 25 8:17 / /run/private/卷\040空格/volume ro,nosuid,nodev,noexec - vfat /proc/123/fd/4 ro`, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			mount, err := parseImportMediaMountInfo(test.line)
			if err != nil {
				t.Fatal(err)
			}
			if accepted := matchesImportMediaMount(mount, ext4, device, "63", source, mountpoint); accepted != test.pass {
				t.Errorf("accepted = %t for %+v; want %t", accepted, mount, test.pass)
			}
			if matchesImportMediaMount(mount, ext4, device, "62", source, mountpoint) {
				t.Error("accepted an unrelated mount ID")
			}
		})
	}
	ntfs, err := importMediaSpec("ntfs")
	if err != nil {
		t.Fatal(err)
	}
	line := `63 25 0:55 / /run/private/卷\040空格/volume ro,nosuid,nodev,noexec - fuseblk /dev/sdb1 ro,user_id=0`
	mount, err := parseImportMediaMountInfo(line)
	if err != nil || !matchesImportMediaMount(mount, ntfs, device, "63", source, mountpoint) {
		t.Fatalf("Debian NTFS FUSE mount not recognized: %+v, %v", mount, err)
	}
	mount.source = "/dev/sdb2"
	if matchesImportMediaMount(mount, ntfs, device, "63", source, mountpoint) {
		t.Error("accepted NTFS FUSE mounted from a different source")
	}
}
