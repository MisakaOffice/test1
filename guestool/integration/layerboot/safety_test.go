package layerboot

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestFixtureChainConfinement(t *testing.T) {
	dir := t.TempDir()
	putHeader := func(name, backing string, features uint64) {
		t.Helper()
		header := make([]byte, 4096)
		copy(header, "QFI\xfb")
		binary.BigEndian.PutUint32(header[4:], 3)
		binary.BigEndian.PutUint32(header[20:], 12)
		binary.BigEndian.PutUint64(header[24:], 4<<20)
		binary.BigEndian.PutUint64(header[72:], features)
		if backing != "" {
			binary.BigEndian.PutUint64(header[8:], 104)
			binary.BigEndian.PutUint32(header[16:], uint32(len(backing)))
			copy(header[104:], backing)
		}
		if err := os.WriteFile(filepath.Join(dir, name), header, 0600); err != nil {
			t.Fatal(err)
		}
	}
	putHeader("image.qcow2", "", 0)
	putHeader("version.qcow2", "image.qcow2", 0)
	putHeader("active.qcow2", "version.qcow2", 0)
	putHeader("cycle.qcow2", "cycle.qcow2", 0)
	putHeader("data.qcow2", "", 1<<2)
	putHeader("escape.qcow2", "../outside.qcow2", 0)
	putHeader("protocol.qcow2", "file:outside.qcow2", 0)
	putHeader("foreign.qcow2", `other\outside.qcow2`, 0)
	putHeader("missing.qcow2", "absent.qcow2", 0)
	if chain, err := localFixtureChain(dir, "active.qcow2"); err != nil || !slices.Equal(chain, []string{"active.qcow2", "version.qcow2", "image.qcow2"}) {
		t.Fatalf("local L2 → L1 → L0: %q, %v", chain, err)
	}
	for _, image := range []string{
		"cycle.qcow2", "data.qcow2", "escape.qcow2", "protocol.qcow2", "foreign.qcow2", "missing.qcow2",
		"../image.qcow2", `C:\example\image.qcow2`, "file:image.qcow2", "-image.qcow2", "image.qcow2\n",
	} {
		if _, err := localFixtureChain(dir, image); err == nil {
			t.Errorf("unsafe fixture accepted: %q", image)
		}
	}
	t.Run("symlink", func(t *testing.T) {
		link := filepath.Join(dir, "link.qcow2")
		if err := os.Symlink(filepath.Join(dir, "image.qcow2"), link); err != nil {
			t.Skipf("cannot create a symlink on this test filesystem: %v", err)
		}
		if _, err := localFixtureChain(dir, filepath.Base(link)); err == nil {
			t.Fatal("qcow2 symlink accepted")
		}
	})
}

func TestRuntimeEnvelope(t *testing.T) {
	const reply = `{"protocol":1,"ok":true,"command":"layer-prepare","result":{"system_id":"demo","versions":["initial"],"version":"initial","role":"guest","image":"active.qcow2"}}`
	result, err := decodeLayerResult([]byte(reply), "layer-prepare")
	if err != nil || result.SystemID != "demo" || result.Version != "initial" || result.Role != "guest" || result.Image != "active.qcow2" {
		t.Fatalf("unexpected layer result: %+v, %v", result, err)
	}
	for _, invalid := range []string{
		strings.Replace(reply, `"protocol":1`, `"protocol":2`, 1),
		strings.Replace(reply, `"ok":true`, `"ok":false`, 1),
		strings.Replace(reply, `"command":"layer-prepare"`, `"command":"layer-reset"`, 1),
		strings.Replace(reply, `"system_id":"demo"`, `"system_id":"other"`, 1),
		strings.Replace(reply, `"versions":["initial"]`, `"versions":[]`, 1),
		strings.Replace(reply, `"version":"initial"`, `"version":"v2"`, 1),
		strings.Replace(reply, `"role":"guest"`, `"role":"unknown"`, 1),
		strings.Replace(reply, `"image":"active.qcow2"`, `"image":"../active.qcow2"`, 1),
		strings.Replace(reply, `,"image":"active.qcow2"`, "", 1),
		`{"protocol":1,"ok":true,"command":"layer-prepare","result":null}`,
		reply + "\n{}",
	} {
		if _, err := decodeLayerResult([]byte(invalid), "layer-prepare"); err == nil {
			t.Errorf("invalid reply accepted: %s", invalid)
		}
	}
}
