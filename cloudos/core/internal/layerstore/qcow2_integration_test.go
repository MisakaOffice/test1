package layerstore

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestRealQEMUOfflineLifecycle(t *testing.T) {
	for _, tool := range []string{"qemu-img", "qemu-io"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not on PATH", tool)
		}
	}
	request := Request{SystemsDir: t.TempDir(), SystemID: "media-" + strings.Repeat("0", 64), Role: "admin"}
	dir := filepath.Join(request.SystemsDir, request.SystemID)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	command := func(tool string, args ...string) []byte {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), tool, args...)
		cmd.Dir = dir
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s %q: %v: %s", tool, args, err, output)
		}
		return output
	}
	qio := func(image string, readOnly bool, commands ...string) {
		t.Helper()
		args := []string{"-f", "qcow2"}
		if readOnly {
			args = append(args, "-r")
		}
		for _, entry := range commands {
			args = append(args, "-c", entry)
		}
		command("qemu-io", append(args, image)...)
	}
	operate := func(operation string, request Request) State {
		t.Helper()
		state, err := Run(t.Context(), operation, request)
		if err != nil {
			t.Fatalf("%s: %v", operation, err)
		}
		return state
	}
	assertChain := func(image, parent string) {
		t.Helper()
		output := command("qemu-img", "info", "--output=json", "--backing-chain", "--", image)
		var chain []struct {
			BackingFile string `json:"backing-filename"`
		}
		if err := json.Unmarshal(output, &chain); err != nil || len(chain) != 3 || chain[0].BackingFile != parent || chain[1].BackingFile != "image.qcow2" || chain[2].BackingFile != "" {
			t.Fatalf("invalid three-file chain: %v: %s", err, output)
		}
	}
	command("qemu-img", "create", "-f", "qcow2", "image.qcow2", "2M")
	qio("image.qcow2", false, "write -P 0x11 0 512", "write -P 0x22 128k 512")
	baseOnly := snapshot(t, dir)
	if listed := operate("list", request); listed.Version != "initial" || len(listed.Versions) != 1 || listed.Image != "" {
		t.Fatalf("unexpected list result: %+v", listed)
	}
	if inspected := operate("inspect", request); inspected.Image != "" || !reflect.DeepEqual(snapshot(t, dir), baseOnly) {
		t.Fatal("read-only operations initialized the repository")
	}
	guest := request
	guest.Role = "guest"
	user := request
	user.Role = "user"
	adminInitial := operate("prepare", request)
	guestInitial := operate("prepare", guest)
	userInitial := operate("prepare", user)
	qio(adminInitial.Image, false, "write -P 0x33 0 512", "write -z 128k 512")
	qio(guestInitial.Image, false, "write -P 0x44 0 512")
	qio(userInitial.Image, false, "write -P 0x55 0 512")
	beforeRelease := snapshot(t, dir)
	if inspected := operate("inspect", request); inspected.Image != adminInitial.Image || !reflect.DeepEqual(snapshot(t, dir), beforeRelease) {
		t.Fatal("inspect changed files or selected the wrong layer")
	}
	publish := request
	publish.NewVersion = "release.2"
	adminRelease := operate("publish", publish)
	assertChain(adminRelease.Image, "v-release.2.qcow2")
	if adminRelease.Version != publish.NewVersion || !reflect.DeepEqual(adminRelease.Versions, []string{"initial", "release.2"}) {
		t.Fatalf("unexpected publish state: %+v", adminRelease)
	}
	afterRelease := snapshot(t, dir)
	for name, previous := range beforeRelease {
		if afterRelease[name] != previous {
			t.Errorf("publish changed preexisting image %q", name)
		}
	}
	qio(adminRelease.Image, true, "read -P 0x33 0 512", "read -P 0 128k 512")
	qio(adminRelease.Image, false, "write -P 0x66 256k 512")
	publish.NewVersion = "release.3"
	adminNext := operate("publish", publish)
	assertChain(adminNext.Image, "v-release.3.qcow2")
	qio(adminNext.Image, true, "read -P 0x33 0 512", "read -P 0 128k 512", "read -P 0x66 256k 512")
	if listed := operate("list", guest); listed.Version != "release.3" || !reflect.DeepEqual(listed.Versions, []string{"initial", "release.2", "release.3"}) {
		t.Fatalf("default release not advanced: %+v", listed)
	}
	if inspected := operate("inspect", guest); inspected.Image != "" {
		t.Fatal("new version inherited an old guest layer")
	}
	guest.Version = "initial"
	beforeReset := snapshot(t, dir)
	reset := operate("reset", guest)
	if reset.Image != guestInitial.Image {
		t.Fatalf("reset did not select initial guest layer: %+v", reset)
	}
	qio(reset.Image, true, "read -P 0x11 0 512", "read -P 0x22 128k 512")
	qio(userInitial.Image, true, "read -P 0x55 0 512")
	qio(adminInitial.Image, true, "read -P 0x33 0 512")
	qio("image.qcow2", true, "read -P 0x11 0 512", "read -P 0x22 128k 512")
	afterReset := snapshot(t, dir)
	delete(beforeReset, reset.Image)
	delete(afterReset, reset.Image)
	if !reflect.DeepEqual(afterReset, beforeReset) || afterReset["image.qcow2"] != baseOnly["image.qcow2"] {
		t.Fatal("reset or publish changed another layer or the baseline")
	}
}

func TestRealQEMURejectsCompressedBaseline(t *testing.T) {
	if _, err := exec.LookPath("qemu-img"); err != nil {
		t.Skip("qemu-img not on PATH")
	}
	request, dir := seedStore(t, "compressed")
	raw := filepath.Join(t.TempDir(), "fixture.raw")
	if err := os.WriteFile(raw, []byte(strings.Repeat("z", 65536)), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "qemu-img", "convert", "-c", "-f", "raw", "-O", "qcow2", raw, "image.qcow2")
	cmd.Dir = dir
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("create compressed qcow2: %v: %s", err, output)
	}
	before := snapshot(t, dir)
	if _, err := Run(t.Context(), "prepare", request); err == nil || !strings.Contains(err.Error(), "uncompressed") {
		t.Fatalf("prepare compressed baseline = %v", err)
	}
	if !reflect.DeepEqual(snapshot(t, dir), before) {
		t.Fatal("rejecting an unsupported baseline changed the store")
	}
}
