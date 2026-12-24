package layerstore

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const fixtureSize = 2 << 20

func fixtureImage(parent, payload string) []byte {
	data := make([]byte, 512)
	copy(data, "QFI\xfb")
	binary.BigEndian.PutUint32(data[4:], 3)
	binary.BigEndian.PutUint32(data[20:], 9)
	binary.BigEndian.PutUint64(data[24:], fixtureSize)
	binary.BigEndian.PutUint32(data[36:], 64)
	binary.BigEndian.PutUint32(data[96:], 4)
	binary.BigEndian.PutUint32(data[100:], 104)
	if parent != "" {
		binary.BigEndian.PutUint32(data[104:], 0xe2792aca)
		binary.BigEndian.PutUint32(data[108:], 5)
		copy(data[112:], "qcow2")
		binary.BigEndian.PutUint64(data[8:], 128)
		binary.BigEndian.PutUint32(data[16:], uint32(len(parent)))
		copy(data[128:], parent)
	}
	copy(data[400:], payload)
	return data
}

func seedStore(t *testing.T, id string) (Request, string) {
	t.Helper()
	request := Request{SystemsDir: t.TempDir(), SystemID: id, Role: "admin"}
	dir := filepath.Join(request.SystemsDir, request.SystemID)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, dir, "image.qcow2", "", "baseline")
	return request, dir
}

func writeFixture(t *testing.T, dir, name, parent, payload string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), fixtureImage(parent, payload), 0600); err != nil {
		t.Fatal(err)
	}
}

func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	files := make(map[string]string, len(entries))
	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		files[entry.Name()] = string(data)
	}
	return files
}

func fakeQEMU(_ context.Context, dir string, args ...string) ([]byte, error) {
	path := filepath.Join(dir, args[len(args)-1])
	switch args[0] {
	case "check":
		return []byte(`{"format":"qcow2","check-errors":0}`), nil
	case "create":
		path = filepath.Join(dir, args[len(args)-2])
		for _, option := range strings.Split(strings.Join(args, ","), ",") {
			if parent, ok := strings.CutPrefix(option, "backing_file="); ok {
				return nil, os.WriteFile(path, fixtureImage(parent, ""), 0600)
			}
		}
	case "rebase":
		if !reflect.DeepEqual(args[:len(args)-1], []string{"rebase", "-f", "qcow2", "-b", "image.qcow2", "-F", "qcow2", "--"}) {
			return nil, fmt.Errorf("expected a safe rebase onto L0, got %q", args)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		return nil, os.WriteFile(path, fixtureImage("image.qcow2", string(data[400:])), 0600)
	}
	return nil, fmt.Errorf("unexpected qemu-img arguments: %q", args)
}

func runFixture(t *testing.T, operation string, request Request) State {
	t.Helper()
	state, err := run(context.Background(), operation, request, fakeQEMU)
	if err != nil {
		t.Fatalf("%s: %v", operation, err)
	}
	return state
}

func TestReadOnlyBeforeAndAfterPrepare(t *testing.T) {
	request, dir := seedStore(t, "media-"+strings.Repeat("a", 64))
	baseOnly := snapshot(t, dir)
	for _, operation := range []string{"list", "inspect"} {
		state := runFixture(t, operation, request)
		if state.Version != "initial" || !reflect.DeepEqual(state.Versions, []string{"initial"}) || state.Image != "" {
			t.Fatalf("%s on unprepared system = %+v", operation, state)
		}
	}
	if !reflect.DeepEqual(snapshot(t, dir), baseOnly) {
		t.Fatal("read-only commands initialized the store")
	}
	prepared := runFixture(t, "prepare", request)
	if prepared.Image == "" || prepared.Image != filepath.Base(prepared.Image) || prepared.Role != "admin" {
		t.Fatalf("prepare returned %+v", prepared)
	}
	writeFixture(t, dir, prepared.Image, "v-initial.qcow2", "edits")
	before := snapshot(t, dir)
	if inspected := runFixture(t, "inspect", request); !reflect.DeepEqual(inspected, prepared) {
		t.Fatalf("inspect = %+v, want %+v", inspected, prepared)
	}
	if again := runFixture(t, "prepare", request); !reflect.DeepEqual(again, prepared) {
		t.Fatalf("prepare = %+v, want %+v", again, prepared)
	}
	if !reflect.DeepEqual(snapshot(t, dir), before) {
		t.Fatal("inspecting or re-preparing changed files")
	}
}

func TestPublishKeepsSourceAndResetOnlyReplacesSelectedRole(t *testing.T) {
	request, dir := seedStore(t, "school")
	admin := runFixture(t, "prepare", request)
	writeFixture(t, dir, admin.Image, "v-initial.qcow2", "admin changes")
	guest := request
	guest.Role = "guest"
	guestState := runFixture(t, "prepare", guest)
	writeFixture(t, dir, guestState.Image, "v-initial.qcow2", "guest changes")
	before := snapshot(t, dir)
	publish := request
	publish.NewVersion = "release.2"
	published := runFixture(t, "publish", publish)
	if published.Version != publish.NewVersion || published.Role != "admin" || published.Image == "" || !reflect.DeepEqual(published.Versions, []string{"initial", "release.2"}) {
		t.Fatalf("unexpected publish result: %+v", published)
	}
	after := snapshot(t, dir)
	for name, content := range before {
		if strings.HasSuffix(name, ".qcow2") && after[name] != content {
			t.Fatalf("publish modified %s", name)
		}
	}
	if after["v-release.2.qcow2"] != string(fixtureImage("image.qcow2", "admin changes")) ||
		after[published.Image] != string(fixtureImage("v-release.2.qcow2", "")) {
		t.Fatal("publish did not copy admin changes into an independent L1 and return its clean L2")
	}
	if listed := runFixture(t, "list", request); listed.Version != "release.2" {
		t.Fatalf("default = %s", listed.Version)
	}
	if inspected := runFixture(t, "inspect", guest); inspected.Image != "" {
		t.Fatal("publishing carried the old guest's L2 into the new version")
	}
	guest.Version = "initial"
	if reset := runFixture(t, "reset", guest); reset.Image != guestState.Image {
		t.Fatalf("reset selected %+v instead of %+v", reset, guestState)
	}
	after[guestState.Image] = string(fixtureImage("v-initial.qcow2", ""))
	if !reflect.DeepEqual(snapshot(t, dir), after) {
		t.Fatal("reset changed something other than the selected active L2")
	}
}

func TestFailedWritesLeaveRepositoryUnchanged(t *testing.T) {
	request, dir := seedStore(t, "school")
	ctx := context.Background()
	initial := snapshot(t, dir)
	failure := errors.New("simulated qemu failure")
	for _, operation := range []string{"prepare", "publish", "reset"} {
		t.Run(operation, func(t *testing.T) {
			if operation == "publish" {
				runFixture(t, "prepare", request)
			}
			before := snapshot(t, dir)
			target := request
			if operation == "publish" {
				target.NewVersion = "v2"
			}
			if operation == "reset" {
				target.Role = "guest"
			}
			creates := 0
			_, err := run(ctx, operation, target, func(ctx context.Context, dir string, args ...string) ([]byte, error) {
				output, err := fakeQEMU(ctx, dir, args...)
				if args[0] == "create" {
					creates++
					if creates == 2 {
						return nil, failure
					}
				}
				return output, err
			})
			if !errors.Is(err, failure) || !reflect.DeepEqual(snapshot(t, dir), before) {
				t.Fatalf("failure did not roll back %s: %v", operation, err)
			}
			if operation == "prepare" && !reflect.DeepEqual(before, initial) {
				t.Fatal("fresh test store unexpectedly initialized")
			}
		})
	}
}

func TestCanceledResetPreservesExistingEdits(t *testing.T) {
	request, dir := seedStore(t, "school")
	prepared := runFixture(t, "prepare", request)
	writeFixture(t, dir, prepared.Image, versionImage("initial"), "keep admin edits")
	before := snapshot(t, dir)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, err := run(ctx, "reset", request, func(ctx context.Context, dir string, args ...string) ([]byte, error) {
		output, err := fakeQEMU(ctx, dir, args...)
		if args[0] == "check" && strings.HasPrefix(args[len(args)-1], ".layerstore-tmp-") {
			cancel()
		}
		return output, err
	})
	if !errors.Is(err, context.Canceled) || !reflect.DeepEqual(snapshot(t, dir), before) {
		t.Fatalf("canceled reset did not preserve active writes: %v", err)
	}
}

func TestStoreRejectsUnsafeRequestOrImageBeforeQEMU(t *testing.T) {
	request, dir := seedStore(t, "school")
	ctx := context.Background()
	noQEMU := func(context.Context, string, ...string) ([]byte, error) {
		t.Fatal("unsafe input reached qemu-img")
		return nil, nil
	}
	for _, id := range []string{"../other", "school/other", `school\other`, "Q:", "school.", strings.Repeat("a", 129)} {
		invalid := request
		invalid.SystemID = id
		if _, err := run(ctx, "prepare", invalid, noQEMU); err == nil {
			t.Errorf("accepted system ID %q", id)
		}
	}
	invalidRole := request
	invalidRole.Role = "root"
	if _, err := run(ctx, "inspect", invalidRole, noQEMU); err == nil {
		t.Error("accepted unsupported role")
	}
	for _, parent := range []string{"../other.qcow2", "file:/tmp/outside.qcow2", "other.qcow2"} {
		writeFixture(t, dir, "image.qcow2", parent, "")
		if _, err := run(ctx, "prepare", request, noQEMU); err == nil {
			t.Errorf("accepted non-independent baseline with parent %q", parent)
		}
	}
	writeFixture(t, dir, "image.qcow2", "", "")
	admin := runFixture(t, "prepare", request)
	writeFixture(t, dir, admin.Image, "./v-initial.qcow2", "")
	for _, operation := range []string{"inspect", "reset"} {
		if _, err := run(ctx, operation, request, noQEMU); err == nil {
			t.Errorf("%s accepted non-basename reference to correct parent", operation)
		}
	}
}

func TestConcurrentOperationsRejectBusySystem(t *testing.T) {
	request, _ := seedStore(t, "school")
	ctx := context.Background()
	started, resume := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := run(ctx, "prepare", request, func(ctx context.Context, dir string, args ...string) ([]byte, error) {
			select {
			case <-started:
			default:
				close(started)
				<-resume
			}
			return fakeQEMU(ctx, dir, args...)
		})
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("writer stopped before qemu-img: %v", err)
	case <-started:
	}
	for _, operation := range []string{"prepare", "reset", "list", "inspect"} {
		if _, err := run(ctx, operation, request, fakeQEMU); !errors.Is(err, ErrBusy) {
			t.Errorf("%s while locked = %v", operation, err)
		}
	}
	close(resume)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if inspected := runFixture(t, "inspect", request); inspected.Image == "" {
		t.Fatal("lock was not released after prepare")
	}
}

func TestReadOnlyInspectionExcludesWritersOnSameSystem(t *testing.T) {
	request, dir := seedStore(t, "school")
	runFixture(t, "prepare", request)
	before := snapshot(t, dir)
	started, resume := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := run(context.Background(), "inspect", request, func(ctx context.Context, dir string, args ...string) ([]byte, error) {
			select {
			case <-started:
			default:
				close(started)
				<-resume
			}
			return fakeQEMU(ctx, dir, args...)
		})
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("inspect stopped before qemu-img: %v", err)
	case <-started:
	}
	if !reflect.DeepEqual(snapshot(t, dir), before) {
		t.Error("inspection created or changed files while running")
	}
	if _, err := run(context.Background(), "reset", request, fakeQEMU); !errors.Is(err, ErrBusy) {
		t.Errorf("reset during inspect = %v, want ErrBusy", err)
	}
	runFixture(t, "list", request)
	other := request
	other.SystemID = "other"
	otherDir := filepath.Join(request.SystemsDir, other.SystemID)
	if err := os.Mkdir(otherDir, 0700); err != nil {
		t.Error(err)
	} else {
		writeFixture(t, otherDir, "image.qcow2", "", "independent system")
		if _, err := run(context.Background(), "prepare", other, fakeQEMU); err != nil {
			t.Errorf("inspection blocked a different system: %v", err)
		}
	}
	close(resume)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestPublishRejectsUnlistedDestinationRoleFiles(t *testing.T) {
	request, dir := seedStore(t, "school")
	runFixture(t, "prepare", request)
	request.NewVersion = "v2"
	guest, _ := roleImages(request.NewVersion, "guest")
	writeFixture(t, dir, guest, versionImage(request.NewVersion), "do not adopt or replace")
	before := snapshot(t, dir)
	if _, err := run(context.Background(), "publish", request, fakeQEMU); err == nil {
		t.Error("published over unlisted role data")
	}
	if !reflect.DeepEqual(snapshot(t, dir), before) {
		t.Error("failed publish changed the repository")
	}
}

func TestStoreDoesNotFollowSymlinks(t *testing.T) {
	symlink := func(t *testing.T, target, name string) {
		t.Helper()
		if err := os.Symlink(target, name); err != nil {
			t.Skipf("cannot create fixture symlink: %v", err)
		}
	}
	for _, entry := range []string{"systems directory", "system directory", "baseline", "parent", "active", "restore", "catalog"} {
		t.Run(entry, func(t *testing.T) {
			request, dir := seedStore(t, "school")
			other := t.TempDir()
			prepared := runFixture(t, "prepare", request)
			operation := "prepare"
			switch entry {
			case "systems directory":
				request.SystemsDir = filepath.Join(other, "alias")
				symlink(t, filepath.Dir(dir), request.SystemsDir)
			case "system directory":
				request.SystemID = "alias"
				symlink(t, dir, filepath.Join(request.SystemsDir, request.SystemID))
			default:
				_, restore := roleImages("initial", request.Role)
				name := map[string]string{"baseline": "image.qcow2", "parent": "v-initial.qcow2", "active": prepared.Image, "restore": restore, "catalog": catalogName}[entry]
				original := filepath.Join(dir, name)
				target := filepath.Join(other, name)
				if entry == "catalog" {
					if err := os.WriteFile(target, []byte(`{"versions":["initial","invented"]}`), 0600); err != nil {
						t.Fatal(err)
					}
					operation = "list"
				} else if err := os.Rename(original, target); err != nil {
					t.Fatal(err)
				} else if entry == "active" {
					operation = "reset"
				}
				symlink(t, target, original)
			}
			before := snapshot(t, dir)
			if _, err := run(t.Context(), operation, request, func(context.Context, string, ...string) ([]byte, error) {
				t.Fatal("symlink reached qemu-img")
				return nil, nil
			}); err == nil {
				t.Fatal("accepted a symlink in the store")
			}
			if !reflect.DeepEqual(snapshot(t, dir), before) {
				t.Fatal("operation changed symlinked files")
			}
		})
	}
}

func TestLongVersionNamesFitFirmwareBasename(t *testing.T) {
	request, _ := seedStore(t, strings.Repeat("x", 128))
	runFixture(t, "prepare", request)
	request.NewVersion = strings.Repeat("y", 128)
	state := runFixture(t, "publish", request)
	if state.Version != request.NewVersion || len(state.Image) > 127 || state.Image != filepath.Base(state.Image) {
		t.Fatalf("long version produced an unsafe boot selection: %+v", state)
	}
	request.NewVersion = ""
	if inspected := runFixture(t, "inspect", request); !reflect.DeepEqual(state, inspected) {
		t.Fatalf("long version inspect = %+v, want %+v", inspected, state)
	}
}
