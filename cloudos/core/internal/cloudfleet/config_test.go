package cloudfleet

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const configJSON = `{"server_url":"https://fleet.example:9843/","enrollment_token":"pair-once","name":"教室 01","mac":"02:11:22:33:44:55","aliases":{"win01":"教室"}}`

func TestFleetConfigBoundary(t *testing.T) {
	config, err := parseConfig([]byte(configJSON))
	if err != nil || config.ServerURL != "https://fleet.example:9843" || config.AllowPower || config.AllowBoot || config.Aliases["win01"] != "教室" {
		t.Fatal("invalid defaults", err)
	}
	for _, address := range []string{"http://127.0.0.1:9843", "http://[::1]", "http://localhost:9843"} {
		if _, err := parseConfig([]byte(strings.Replace(configJSON, "https://fleet.example:9843", address, 1))); err != nil {
			t.Errorf("%s: %v", address, err)
		}
	}
	for _, address := range []string{"http://fleet.example", "http://localhost.localdomain", "http://127.0.0.1.evil", "https://user@fleet.example", "https://fleet.example?token=1", "https://fleet.example/base", "https://fleet.example#frag", "file:///tmp"} {
		if _, err := parseConfig([]byte(strings.Replace(configJSON, "https://fleet.example:9843", address, 1))); err == nil {
			t.Error("accepted", address)
		}
	}
	for _, bad := range []string{`{}`, configJSON + `{}`, strings.Replace(configJSON, "02:11", "01:11", 1), strings.Replace(configJSON, `"mac"`, `"allow_boot":true,"ALLOW_BOOT":false,"mac"`, 1), strings.Replace(configJSON, `"win01"`, `"win02":"教室","win01"`, 1)} {
		if _, err := parseConfig([]byte(bad)); err == nil {
			t.Error("invalid config accepted")
		}
	}
}

func TestFleetStateAtomicAndBound(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	config, err := parseConfig([]byte(configJSON))
	if err != nil {
		t.Fatal(err)
	}
	state := credentials{ServerURL: config.ServerURL, MAC: config.MAC, MachineID: "local-id", TerminalID: 9, Token: "private"}
	if err := saveState(path, state); err != nil {
		t.Fatal(err)
	}
	state.Last = 18
	if err := saveState(path, state); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "pair-once") {
		t.Fatal("persisted pairing code")
	}
	loaded, err := parseState(data, config, "local-id")
	if err != nil || loaded.Last != 18 || loaded.Token != "private" {
		t.Fatal("invalid state", err)
	}
	if _, err := parseState(data, config, "another-id"); err == nil {
		t.Error("copied state accepted")
	}
	config.ServerURL = "https://different.example"
	if _, err := parseState(data, config, "local-id"); err == nil {
		t.Error("credential was not pinned to endpoint")
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	if len(entries) != 1 {
		t.Fatal("temporary credentials left behind")
	}
}

func TestFleetInstalledOnly(t *testing.T) {
	const root = "1 0 8:3 / / rw,relatime - ext4 /dev/sda3 rw\n"
	if !installed("quiet", root) {
		t.Fatal("installed root rejected")
	}
	for _, pair := range [][2]string{{"boot=live", root}, {"cloudos.pxe=1", root}, {"", root + root}, {"", strings.Replace(root, "ext4", "overlay", 1)}, {"", root + "2 1 0:31 / /run/live/medium rw - ramfs ram rw\n"}, {"", strings.Replace(root, "8:3", "0:5", 1)}} {
		if installed(pair[0], pair[1]) {
			t.Errorf("unsafe environment %v", pair)
		}
	}
}

func TestFleetPrivateRootFiles(t *testing.T) {
	if !privateMode(0600, 0, 1) || !privateMode(0400, 0, 1) {
		t.Fatal("private root file rejected")
	}
	for _, mode := range []os.FileMode{0640, 0604, 0777, 0700, os.ModeSymlink | 0600, os.ModeDir | 0600} {
		if privateMode(mode, 0, 1) {
			t.Errorf("accepted %v", mode)
		}
	}
	if privateMode(0600, 1000, 1) || privateMode(0600, 0, 2) {
		t.Fatal("accepted wrong owner or hard link")
	}
}

func TestFleetPowerArguments(t *testing.T) {
	for _, item := range []struct {
		kind  string
		delay int
		want  string
	}{{"shutdown", 60, "-P +1"}, {"reboot", 3600, "-r +60"}, {"cancel_shutdown", 0, "-c"}, {"notify", 0, ""}, {"reboot", 59, ""}, {"shutdown", 0, ""}, {"cancel_shutdown", 60, ""}} {
		if got := strings.Join(powerArgs(item.kind, item.delay), " "); got != item.want {
			t.Errorf("%s %d: %q", item.kind, item.delay, got)
		}
	}
}
