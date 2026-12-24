package layerboot

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	baseline     = "image.qcow2"
	initial      = "initial"
	published    = "v2"
	baselineByte = 0x31
	adminByte    = 0xa1
	guestByte    = 0xb2
	userByte     = 0xc3
	roleOffset   = 256 << 10
)

func TestLayerRuntime(t *testing.T) {
	tools := requireTools(t, "qemu-img", "qemu-io")
	temp := t.TempDir()
	cli := runtimeBinary(t, temp)
	systems := filepath.Join(temp, "systems")
	dir := filepath.Join(systems, systemID)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	command(t, dir, tools["qemu-img"], "create", "-f", "qcow2", baseline, "4M")
	fixture := qcowFixture{dir: dir, img: tools["qemu-img"], io: tools["qemu-io"]}
	fixture.write(t, baseline, 0, baselineByte)
	l0Digest := fileSHA(t, filepath.Join(dir, baseline))
	prepare := func(version, role string) []string {
		t.Helper()
		result := callLayer(t, cli, systems, "layer-prepare", version, role)
		return activeChain(t, fixture, result, version, role)
	}
	reset := func(version, role string, expect byte) {
		t.Helper()
		result := callLayer(t, cli, systems, "layer-reset", version, role)
		resetChain := activeChain(t, fixture, result, version, role)
		fixture.read(t, resetChain[0], roleOffset, expect)
		if reselected := prepare(version, role); !slices.Equal(reselected, resetChain) {
			t.Fatalf("reset %s/%s was not selected again: %q vs %q", version, role, resetChain, reselected)
		}
	}
	roles := []struct {
		name    string
		pattern byte
	}{{"admin", adminByte}, {"guest", guestByte}, {"user", userByte}}
	active := make(map[string]string)
	seen := make(map[string]bool)
	var initialL1 string
	for _, role := range roles {
		chain := prepare(initial, role.name)
		if initialL1 == "" {
			initialL1 = chain[1]
		}
		if chain[1] != initialL1 || seen[chain[0]] {
			t.Fatalf("expected a shared L1 and separate L2 for %s: %q, %v", role.name, chain, active)
		}
		active[role.name] = chain[0]
		seen[chain[0]] = true
		fixture.read(t, chain[0], 0, baselineByte)
		fixture.read(t, chain[0], roleOffset, 0)
	}
	initialDigest := fileSHA(t, filepath.Join(dir, initialL1))
	assertVersions(t, callLayer(t, cli, systems, "layer-list", initial, "admin"), initial)
	for _, role := range roles {
		fixture.write(t, active[role.name], roleOffset, role.pattern)
	}
	for _, role := range roles {
		chain := prepare(initial, role.name)
		if chain[0] != active[role.name] {
			t.Fatalf("prepare changed the active layer for %s: %q", role.name, chain)
		}
		fixture.read(t, chain[0], roleOffset, role.pattern)
	}
	fixture.read(t, initialL1, roleOffset, 0)
	reset(initial, "guest", 0)
	fixture.read(t, prepare(initial, "admin")[0], roleOffset, adminByte)
	fixture.read(t, prepare(initial, "user")[0], roleOffset, userByte)
	fixture.write(t, prepare(initial, "guest")[0], roleOffset, guestByte)

	rejectLayer(t, cli, systems, "layer-publish", initial, "guest", "--new-version", published)
	assertVersions(t, callLayer(t, cli, systems, "layer-list", initial, "admin"), initial)
	result := callLayer(t, cli, systems, "layer-publish", initial, "admin", "--new-version", published)
	if result.Version != published || result.Role != "admin" {
		t.Fatalf("publish did not report %s: %+v", published, result)
	}
	if result.Image != "" {
		activeChain(t, fixture, result, published, "admin")
	}
	assertVersions(t, callLayer(t, cli, systems, "layer-list", published, "admin"), initial, published)
	newGuest := prepare(published, "guest")
	newUser := prepare(published, "user")
	if newGuest[1] == initialL1 || newGuest[1] != newUser[1] || newGuest[0] == newUser[0] {
		t.Fatalf("expected a new shared L1 and separate L2s: guest %q, user %q, initial L1 %s", newGuest, newUser, initialL1)
	}
	fixture.read(t, newGuest[1], roleOffset, adminByte)
	fixture.read(t, newGuest[0], 0, baselineByte)
	fixture.read(t, newGuest[0], roleOffset, adminByte)
	fixture.read(t, newUser[0], roleOffset, adminByte)
	fixture.write(t, newUser[0], roleOffset, userByte)
	fixture.read(t, newUser[0], roleOffset, userByte)
	fixture.read(t, newGuest[0], roleOffset, adminByte)
	reset(published, "user", adminByte)

	if oldGuest := prepare(initial, "guest"); oldGuest[1] != initialL1 {
		t.Fatalf("the initial version changed parents after publishing: %q", oldGuest)
	}
	fixture.read(t, prepare(initial, "guest")[0], roleOffset, guestByte)
	fixture.read(t, prepare(initial, "user")[0], roleOffset, userByte)
	fixture.read(t, initialL1, roleOffset, 0)
	fixture.read(t, baseline, roleOffset, 0)
	if got := fileSHA(t, filepath.Join(dir, initialL1)); got != initialDigest {
		t.Fatalf("initial L1 SHA-256 changed: %x → %x", initialDigest, got)
	}
	if got := fileSHA(t, filepath.Join(dir, baseline)); got != l0Digest {
		t.Fatalf("L0 SHA-256 changed: %x → %x", l0Digest, got)
	}
	t.Logf("real qcow2: role L2 writes/reset, admin-only data in %s L1, retained %s, unchanged L0 SHA-256 %x", published, initial, l0Digest)
}

func requireTools(t *testing.T, names ...string) map[string]string {
	t.Helper()
	tools := make(map[string]string, len(names))
	var missing []string
	for _, name := range names {
		path, err := exec.LookPath(name)
		if err != nil {
			missing = append(missing, fmt.Sprintf("%s (%v)", name, err))
			continue
		}
		tools[name] = path
	}
	if len(missing) != 0 {
		t.Skipf("missing trusted tools on PATH: %s", strings.Join(missing, ", "))
	}
	return tools
}

func runtimeBinary(t *testing.T, temp string) string {
	t.Helper()
	if path := os.Getenv("CLOUDOS_LAYERBOOT_RUNTIME"); path != "" {
		path, err := filepath.Abs(path)
		if err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			t.Fatalf("CLOUDOS_LAYERBOOT_RUNTIME must point to the trusted compiled CLI: %s: %v", path, err)
		}
		return path
	}
	tools := requireTools(t, "go")
	name := "cloudos-runtime"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	path := filepath.Join(temp, name)
	module, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(module, "go.mod")); err != nil {
		t.Fatalf("cannot locate the CloudOS core module; when running a standalone test binary, set CLOUDOS_LAYERBOOT_RUNTIME: %v", err)
	}
	stdout, stderr, err := runTool(2*time.Minute, module, tools["go"], "build", "-o", path, "./cmd/cloudos-runtime")
	if err != nil {
		t.Fatalf("build cloudos-runtime: %v\n%s%s", err, stdout, stderr)
	}
	return path
}

func callLayer(t *testing.T, cli, systems, operation, version, role string, extra ...string) layerResult {
	t.Helper()
	args := layerArgs(systems, operation, version, role, extra...)
	output := command(t, systems, cli, args...)
	result, err := decodeLayerResult(output, operation)
	if err != nil {
		t.Fatalf("%v: invalid JSON envelope: %v\n%s", args, err, output)
	}
	if operation != "layer-publish" && (result.Version != version || result.Role != role) {
		t.Fatalf("%v: expected selected %s/%s, got %+v", args, version, role, result)
	}
	return result
}

func rejectLayer(t *testing.T, cli, systems, operation, version, role string, extra ...string) {
	t.Helper()
	args := layerArgs(systems, operation, version, role, extra...)
	stdout, stderr, err := runTool(30*time.Second, systems, cli, args...)
	var failure *exec.ExitError
	var response layerEnvelope
	if !errors.As(err, &failure) || json.Unmarshal(stdout, &response) != nil || response.Protocol != 1 || response.OK ||
		response.Command != operation || response.Result != nil || response.Error == nil || response.Error.Code == "" {
		t.Fatalf("expected a structured rejection for %v: %v\n%s%s", args, err, stdout, stderr)
	}
}

func layerArgs(systems, operation, version, role string, extra ...string) []string {
	return append([]string{operation, "--systems-dir", systems, "--system-id", systemID, "--version", version, "--role", role}, extra...)
}

func assertVersions(t *testing.T, result layerResult, want ...string) {
	t.Helper()
	slices.Sort(result.Versions)
	if !slices.Equal(result.Versions, want) {
		t.Fatalf("listed versions = %q, want %q", result.Versions, want)
	}
}

func activeChain(t *testing.T, fixture qcowFixture, result layerResult, version, role string) []string {
	t.Helper()
	if result.Version != version || result.Role != role {
		t.Fatalf("expected %s/%s in layer result: %+v", version, role, result)
	}
	chain := fixture.chain(t, result.Image)
	if len(chain) != 3 || chain[2] != baseline {
		t.Fatalf("want L2 → L1 → L0 (%s), got %q", baseline, chain)
	}
	return chain
}

type qcowFixture struct{ dir, img, io string }

func (fixture qcowFixture) chain(t *testing.T, image string) []string {
	t.Helper()
	chain, err := localFixtureChain(fixture.dir, image)
	if err != nil {
		t.Fatalf("refusing to pass %q to QEMU: %v", image, err)
	}
	output := command(t, fixture.dir, fixture.img, "info", "--output=json", "--backing-chain", "-f", "qcow2", image)
	var info []struct {
		Format  string `json:"format"`
		Backing string `json:"backing-filename"`
	}
	if err := json.Unmarshal(output, &info); err != nil || len(info) != len(chain) {
		t.Fatalf("qemu-img did not confirm %q: %v\n%s", chain, err, output)
	}
	for position, member := range info {
		var parent string
		if position+1 < len(chain) {
			parent = chain[position+1]
		}
		if member.Format != "qcow2" || member.Backing != parent {
			t.Fatalf("qemu-img reported an unexpected chain for %q: %s", image, output)
		}
	}
	return chain
}

func (fixture qcowFixture) write(t *testing.T, image string, offset int64, pattern byte) {
	t.Helper()
	fixture.chain(t, image)
	command(t, fixture.dir, fixture.io, "-f", "qcow2", "-c", fmt.Sprintf("write -P 0x%02x %d 512", pattern, offset), image)
}

func (fixture qcowFixture) read(t *testing.T, image string, offset int64, pattern byte) {
	t.Helper()
	fixture.chain(t, image)
	output, stderr, err := runTool(30*time.Second, fixture.dir, fixture.io, "-r", "-f", "qcow2", "-c", fmt.Sprintf("read -q -P 0x%02x %d 512", pattern, offset), image)
	if err != nil || len(output) != 0 || len(stderr) != 0 {
		t.Fatalf("%s at offset %d: expected 512 bytes of 0x%02x: %v\n%s%s", image, offset, pattern, err, output, stderr)
	}
}

func fileSHA(t *testing.T, name string) [sha256.Size]byte {
	t.Helper()
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return sha256.Sum256(data)
}

func command(t *testing.T, dir, program string, args ...string) []byte {
	t.Helper()
	stdout, stderr, err := runTool(30*time.Second, dir, program, args...)
	if err != nil {
		t.Fatalf("%s %q: %v\n%s%s", filepath.Base(program), args, err, stdout, stderr)
	}
	return stdout
}

func runTool(timeout time.Duration, dir, program string, args ...string) ([]byte, []byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Dir = dir
	var stderr strings.Builder
	cmd.Stderr = &stderr
	stdout, err := cmd.Output()
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	return stdout, []byte(stderr.String()), err
}
