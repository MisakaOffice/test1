package userdisk

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"clouddesktop/cloudos/core/internal/vhdx"
)

var alice = Owner{ID: "alice", WindowsSID: "S-1-5-21-100-200-300-1001"}
var bob = Owner{ID: "bob", WindowsSID: "S-1-5-21-100-200-300-1002"}

func testManager(t *testing.T) Manager {
	t.Helper()
	root := t.TempDir()
	manager := Manager{Root: filepath.Join(root, "CloudOS"), RegistryRoot: filepath.Join(root, "registry"), ReserveBytes: 32 * mib}
	for _, path := range []string{manager.Root, manager.RegistryRoot} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return manager
}

func TestReadOnlyEmptyStore(t *testing.T) {
	manager := testManager(t)
	opts := storeOptions{fixture: true}
	status, err := manager.runStore(t.Context(), alice, 0, false, opts)
	if err != nil || status != (Status{State: StateNotCreated}) {
		t.Fatalf("status = %+v, %v", status, err)
	}
	if commitments, err := manager.storeCommitments(t.Context(), opts); err != nil || commitments != 0 {
		t.Fatalf("commitments = %d, %v", commitments, err)
	}
	assertEmpty(t, manager.Root, manager.RegistryRoot)
}

func TestUserDataSeparatesFlatInstanceImagesFromOwnerDirectories(t *testing.T) {
	manager := testManager(t)
	data := filepath.Join(manager.Root, "UserData")
	if err := os.Mkdir(data, 0700); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{".ext4", ".vhdx"} {
		if err := os.WriteFile(filepath.Join(data, strings.Repeat("a", 32)+suffix), []byte("instance"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	options := storeOptions{fixture: true}
	if growth, err := manager.storeCommitments(t.Context(), options); err != nil || growth != 0 {
		t.Fatalf("instance images mistaken for owner directories: %d, %v", growth, err)
	}
	if err := os.Symlink(".", filepath.Join(data, strings.Repeat("b", 32)+".vhdx")); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.storeCommitments(t.Context(), options); err == nil {
		t.Fatal("accepted a redirected instance image")
	}
}

func TestQuotaRefusalDoesNotStage(t *testing.T) {
	manager := testManager(t)
	opts := storeOptions{fixture: true, freeSpace: func(*os.File) (int64, error) { return manager.ReserveBytes + MinCapacityBytes, nil }}
	status, err := manager.runStore(t.Context(), alice, MinCapacityBytes, true, opts)
	if status.State == StateAvailable || !errors.Is(err, ErrQuota) {
		t.Fatalf("create = %+v, %v", status, err)
	}
	assertEmpty(t, manager.Root, manager.RegistryRoot)
}

func TestRejectSymlinkAndOrphanWithoutCleanup(t *testing.T) {
	manager := testManager(t)
	opts := storeOptions{fixture: true}
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.Mkdir(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	dataRoot := filepath.Join(manager.Root, "UserData")
	if err := os.Symlink(outside, dataRoot); err != nil {
		t.Fatal(err)
	}
	status, err := manager.runStore(t.Context(), alice, MinCapacityBytes, true, opts)
	if status.State != StateUnavailable || err == nil {
		t.Fatalf("symlink create = %+v, %v", status, err)
	}
	assertEmpty(t, outside, manager.RegistryRoot)
	if err := os.Remove(dataRoot); err != nil {
		t.Fatal(err)
	}
	ownerDir := filepath.Join(dataRoot, alice.ID)
	if err := os.MkdirAll(ownerDir, 0o700); err != nil {
		t.Fatal(err)
	}
	orphan := filepath.Join(ownerDir, "47ed9f9f-591a-4236-b4a1-269834f862bc.vhdx")
	if err := os.WriteFile(orphan, []byte("existing disk"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, create := range []bool{false, true} {
		status, err = manager.runStore(t.Context(), alice, MinCapacityBytes, create, opts)
		if status.State != StateUnavailable || err == nil {
			t.Fatalf("orphan operation = %+v, %v", status, err)
		}
	}
	if _, err := manager.storeCommitments(t.Context(), opts); err == nil {
		t.Fatal("orphan was not accounted for")
	}
	if data, err := os.ReadFile(orphan); err != nil || string(data) != "existing disk" {
		t.Fatalf("orphan changed: %q, %v", data, err)
	}
	assertEmpty(t, manager.RegistryRoot)
}

func TestCorruptRegistryDoesNotBecomeNotCreated(t *testing.T) {
	manager := testManager(t)
	opts := storeOptions{fixture: true}
	file := filepath.Join(manager.RegistryRoot, alice.ID+".json")
	if err := os.WriteFile(file, []byte(`{"protocol":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if status, err := manager.runStore(t.Context(), alice, 0, false, opts); status.State != StateUnavailable || err == nil {
		t.Fatalf("status = %+v, %v", status, err)
	}
	if _, err := manager.storeCommitments(t.Context(), opts); err == nil {
		t.Fatal("corrupt record produced a quota")
	}
	assertEmpty(t, manager.Root)
}

func TestBuildFailureDoesNotRegister(t *testing.T) {
	manager := testManager(t)
	buildErr := errors.New("formatting fixture failed")
	opts := storeOptions{
		fixture: true, freeSpace: func(*os.File) (int64, error) { return 512 * mib, nil },
		build: func(_ context.Context, _ *os.File, _ record, _ bool) (*stagedFile, error) { return nil, buildErr },
	}
	if status, err := manager.runStore(t.Context(), alice, MinCapacityBytes, true, opts); status.State == StateAvailable || !errors.Is(err, buildErr) {
		t.Fatalf("create = %+v, %v", status, err)
	}
	assertEmpty(t, manager.RegistryRoot, filepath.Join(manager.Root, "UserData", alice.ID))
	if status, err := manager.runStore(t.Context(), alice, 0, false, opts); status.State != StateNotCreated || err != nil {
		t.Fatalf("status after failure = %+v, %v", status, err)
	}
}

func TestExistingDiskIsNotRecreatedAndReservesGrowth(t *testing.T) {
	manager := testManager(t)
	free := int64(512 * mib)
	builds := 0
	opts := storeOptions{
		fixture: true, freeSpace: func(*os.File) (int64, error) { return free, nil },
		build: func(_ context.Context, dir *os.File, entry record, _ bool) (*stagedFile, error) {
			builds++
			return syntheticDisk(t, dir, entry, nil)
		},
	}
	status, err := manager.runStore(t.Context(), alice, MinCapacityBytes, true, opts)
	if err != nil || status.State != StateAvailable || !validDiskUUID(status.ID) || !validDiskUUID(status.GPTPartitionID) ||
		status.RelativePath != "UserData/alice/"+status.ID+".vhdx" {
		t.Fatalf("create = %+v, %v", status, err)
	}
	path := filepath.Join(manager.Root, filepath.FromSlash(status.RelativePath))
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, create := range []bool{false, true} {
		got, err := manager.runStore(t.Context(), alice, 2*MinCapacityBytes, create, opts)
		if err != nil || got != status || builds != 1 {
			t.Fatalf("repeat create=%t returned %+v, %v, builds=%d", create, got, err, builds)
		}
	}
	commitments, err := manager.storeCommitments(t.Context(), opts)
	if err != nil || commitments <= 0 || commitments > MinCapacityBytes+growthSafetyBytes {
		t.Fatalf("growth = %d, %v", commitments, err)
	}
	free = manager.ReserveBytes + creationBudget(MinCapacityBytes) + commitments - 1
	if _, err := manager.runStore(t.Context(), bob, MinCapacityBytes, true, opts); !errors.Is(err, ErrQuota) || builds != 1 {
		t.Fatalf("overcommitted second disk: %v, builds=%d", err, builds)
	}
	wrong := Owner{ID: alice.ID, WindowsSID: bob.WindowsSID}
	if _, err := manager.runStore(t.Context(), wrong, MinCapacityBytes, true, opts); !errors.Is(err, ErrInvalidOwner) {
		t.Fatalf("wrong SID was accepted: %v", err)
	}
	wrong = Owner{ID: bob.ID, WindowsSID: alice.WindowsSID}
	if _, err := manager.runStore(t.Context(), wrong, MinCapacityBytes, true, opts); !errors.Is(err, ErrInvalidOwner) {
		t.Fatalf("same SID with another owner was accepted: %v", err)
	}
	after, err := os.Stat(path)
	if err != nil || !os.SameFile(before, after) || before.ModTime() != after.ModTime() {
		t.Fatalf("existing disk was modified, replaced or removed: %v", err)
	}
	if err := os.Rename(path, path+".backup"); err != nil {
		t.Fatal(err)
	}
	if status, err := manager.runStore(t.Context(), alice, MinCapacityBytes, true, opts); status.State != StateUnavailable || err == nil || builds != 1 {
		t.Fatalf("missing registered disk was recreated: %+v, %v, builds=%d", status, err, builds)
	}
	if _, err := manager.storeCommitments(t.Context(), opts); err == nil {
		t.Fatal("missing registered disk released its quota")
	}
}

func TestRechecksQuotaAndDoesNotReplaceConflictingRecord(t *testing.T) {
	for _, test := range []struct {
		name     string
		conflict bool
	}{
		{name: "space disappeared"}, {name: "registration appeared", conflict: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			manager := testManager(t)
			free := int64(512 * mib)
			conflict := filepath.Join(manager.RegistryRoot, alice.ID+".json")
			opts := storeOptions{
				fixture: true, freeSpace: func(*os.File) (int64, error) { return free, nil },
				build: func(_ context.Context, dir *os.File, entry record, _ bool) (*stagedFile, error) {
					if test.conflict {
						if err := os.WriteFile(conflict, []byte("do not replace"), 0o600); err != nil {
							t.Fatal(err)
						}
					} else {
						free = manager.ReserveBytes
					}
					return syntheticDisk(t, dir, entry, nil)
				},
			}
			if status, err := manager.runStore(t.Context(), alice, MinCapacityBytes, true, opts); status.State != StateUnavailable || err == nil {
				t.Fatalf("unexpected create result: %+v, %v", status, err)
			}
			assertEmpty(t, filepath.Join(manager.Root, dataDir, alice.ID))
			if test.conflict {
				if data, err := os.ReadFile(conflict); err != nil || string(data) != "do not replace" {
					t.Fatalf("conflicting registration was changed: %q, %v", data, err)
				}
			} else {
				assertEmpty(t, manager.RegistryRoot)
			}
		})
	}
}

func TestRejectCorruptOrDifferencingDisk(t *testing.T) {
	for _, mode := range []string{"corrupt BAT", "wrong GPT", "differencing"} {
		t.Run(mode, func(t *testing.T) {
			manager := testManager(t)
			var parent *vhdx.ParentSpec
			if mode == "differencing" {
				id, _ := vhdx.NewGUID()
				parent = &vhdx.ParentSpec{DataWriteGUID: id, RelativePath: `..\must-not-open.vhdx`}
			}
			opts := storeOptions{
				fixture: true, freeSpace: func(*os.File) (int64, error) { return 512 * mib, nil },
				build: func(_ context.Context, dir *os.File, entry record, _ bool) (*stagedFile, error) {
					if mode == "wrong GPT" {
						id, _ := vhdx.NewGUID()
						entry.GPTPartitionID = lowerGUID(id)
					}
					disk, err := syntheticDisk(t, dir, entry, parent)
					if err == nil && mode == "corrupt BAT" {
						_, err = disk.WriteAt([]byte{6, 0, 0, 0, 0, 0, 0, 0}, 3*mib)
					}
					return disk, err
				},
			}
			if status, err := manager.runStore(t.Context(), alice, MinCapacityBytes, true, opts); status.State != StateUnavailable || err == nil {
				t.Fatalf("bad disk was registered: %+v, %v", status, err)
			}
			assertEmpty(t, manager.RegistryRoot, filepath.Join(manager.Root, dataDir, alice.ID))
		})
	}
}

func TestRegistryLockAcrossProcesses(t *testing.T) {
	if directory := os.Getenv("CLOUDOS_USERDISK_TEST_LOCK"); directory != "" {
		manager := Manager{Root: filepath.Join(filepath.Dir(directory), "CloudOS"), RegistryRoot: directory, ReserveBytes: mib}
		if _, err := manager.storeCommitments(t.Context(), storeOptions{fixture: true}); !errors.Is(err, ErrBusy) {
			t.Fatalf("expected cross-process lock: %v", err)
		}
		return
	}
	manager := testManager(t)
	store, err := manager.openStore(true, storeOptions{fixture: true})
	if err != nil {
		t.Fatal(err)
	}
	defer store.close()
	command := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestRegistryLockAcrossProcesses$")
	command.Env = append(os.Environ(), "CLOUDOS_USERDISK_TEST_LOCK="+manager.RegistryRoot)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("lock subprocess: %v: %s", err, output)
	}
}

func TestRealPersonalDiskFixture(t *testing.T) {
	for _, tool := range []string{"mkntfs", "ntfscp", "ntfscat", "qemu-img"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s unavailable", tool)
		}
	}
	manager := testManager(t)
	opts := storeOptions{fixture: true}
	status, err := manager.runStore(t.Context(), alice, MinCapacityBytes, true, opts)
	if err != nil || status.State != StateAvailable {
		t.Fatalf("real create = %+v, %v", status, err)
	}
	if got, err := manager.runStore(t.Context(), alice, 0, false, opts); err != nil || got != status {
		t.Fatalf("real status = %+v, %v", got, err)
	}
	image := filepath.Join(manager.Root, filepath.FromSlash(status.RelativePath))
	checkFixtureImage(t, image, status)
}

func checkFixtureImage(t *testing.T, image string, status Status) {
	t.Helper()
	info, err := vhdx.Inspect(image)
	if err != nil || lowerGUID(info.VirtualDiskID) != status.ID || info.HasParent || info.LeaveBlocksAllocated || info.VirtualDiskSize != MinCapacityBytes {
		t.Fatalf("real image = %+v, %v", info, err)
	}
	command := exec.CommandContext(t.Context(), "qemu-img", "check", "-f", "vhdx", "--", image)
	if output, err := command.CombinedOutput(); err != nil && !strings.Contains(string(output), "does not support checks") {
		t.Fatalf("qemu-img check: %v: %s", err, output)
	}
	files := t.TempDir()
	rawPath := filepath.Join(files, "disk.raw")
	command = exec.CommandContext(t.Context(), "qemu-img", "convert", "-f", "vhdx", "-O", "raw", "--", image, rawPath)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("qemu-img export: %v: %s", err, output)
	}
	raw, err := os.Open(rawPath)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	volume := filepath.Join(files, "volume.raw")
	size := partitionSectors(status.CapacityBytes) * sectorBytes
	var data bytes.Buffer
	if _, err := data.ReadFrom(io.NewSectionReader(raw, partitionStartLBA*sectorBytes, size)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(volume, data.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	command = exec.CommandContext(t.Context(), "ntfscat", "-a", "0x50", "-i", "5", volume)
	acl, err := command.Output()
	if err != nil || requireSecurityDescriptor(acl, alice.WindowsSID) != nil || requireSecurityDescriptor(acl, bob.WindowsSID) == nil {
		t.Fatalf("exported NTFS root ACL does not bind the selected Windows SID: %x, %v", acl, err)
	}
}

func TestNTFSHostFixture(t *testing.T) {
	root := os.Getenv("CLOUDOS_USERDISK_TEST_NTFS_ROOT")
	registry := os.Getenv("CLOUDOS_USERDISK_TEST_REGISTRY_ROOT")
	if root == "" || registry == "" {
		t.Skip("requires separately prepared, disposable, empty NTFS and ext4 fixtures")
	}
	for _, path := range []string{root, registry} {
		entries, err := os.ReadDir(path)
		if err != nil || len(entries) != 0 {
			t.Fatalf("fixture directory is not empty: %q: %v", path, err)
		}
	}
	manager := Manager{Root: root, RegistryRoot: registry, ReserveBytes: 16 * mib}
	if status, err := manager.Status(t.Context(), alice); err != nil || status.State != StateNotCreated {
		t.Fatalf("host empty status: %+v, %v", status, err)
	}
	assertEmpty(t, root, registry)
	status, err := manager.Create(t.Context(), alice, MinCapacityBytes)
	if err != nil || status.State != StateAvailable {
		t.Fatalf("host create: %+v, %v", status, err)
	}
	if got, err := manager.Status(t.Context(), alice); err != nil || got != status {
		t.Fatalf("host status: %+v, %v", got, err)
	}
	if commitments, err := manager.Commitments(t.Context()); err != nil || commitments <= 0 {
		t.Fatalf("host growth: %d, %v", commitments, err)
	}
	checkFixtureImage(t, filepath.Join(root, filepath.FromSlash(status.RelativePath)), status)
	t.Logf("host created %s; disk ID %s; data partition %s", status.RelativePath, status.ID, status.GPTPartitionID)
}

func syntheticDisk(t *testing.T, dir *os.File, entry record, parent *vhdx.ParentSpec) (*stagedFile, error) {
	t.Helper()
	raw := make([]byte, entry.CapacityBytes)
	id, diskID, partID := recordGUIDs(entry)
	if err := writeGPT(bytesWriterAt(raw), entry.CapacityBytes, diskID, partID); err != nil {
		t.Fatal(err)
	}
	sectors := partitionSectors(entry.CapacityBytes)
	boot := testNTFSBoot(sectors)
	copy(raw[partitionStartLBA*sectorBytes:], boot)
	copy(raw[(partitionStartLBA+sectors-1)*sectorBytes:], boot)
	copy(raw[(partitionStartLBA+4*8)*sectorBytes:], "FILE")
	copy(raw[(partitionStartLBA+8*8)*sectorBytes:], "FILE")
	name := ".synthetic.vhdx"
	if err := vhdx.Create(fdPath(dir)+"/"+name, vhdx.CreateOptions{VirtualDiskSize: uint64(entry.CapacityBytes), BlockSize: blockBytes, VirtualDiskID: id, Parent: parent}); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(fdPath(dir)+"/"+name, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Chmod(0o600); err != nil {
		t.Fatal(err)
	}
	if parent == nil {
		for position, index := range []int64{0, roundedBlocks(entry.CapacityBytes) - 1} {
			start := int64(4*mib + position*blockBytes)
			var bat [8]byte
			binary.LittleEndian.PutUint64(bat[:], uint64(start)|vhdx.PayloadBlockFullyPresent)
			if _, err := file.WriteAt(bat[:], 3*mib+index*8); err != nil {
				t.Fatal(err)
			}
			if _, err := file.WriteAt(raw[index*blockBytes:min((index+1)*blockBytes, entry.CapacityBytes)], start); err != nil {
				t.Fatal(err)
			}
		}
	}
	return &stagedFile{File: file, dir: dir, name: name}, nil
}

func assertEmpty(t *testing.T, paths ...string) {
	t.Helper()
	for _, path := range paths {
		names, err := os.ReadDir(path)
		if !errors.Is(err, fs.ErrNotExist) && (err != nil || len(names) != 0) {
			t.Fatalf("expected no contents at %q: %v, %v", path, names, err)
		}
	}
}
