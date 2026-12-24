package disklayout

import (
	"encoding/json"
	"os"
	"runtime"
	"strings"
	"testing"
)

func TestFleetNewInstallOnly(test *testing.T) {
	for _, manual := range []bool{false, true} {
		root, err := os.OpenRoot(test.TempDir())
		if err != nil {
			test.Fatal(err)
		}
		defer root.Close()
		const path = "etc/tci/cloudos-fleet.json"
		const existing = `{"server_url":"https://manual.example","allow_power":false}`
		if manual {
			if err := root.MkdirAll("etc/tci", 0755); err != nil {
				test.Fatal(err)
			}
			if err := root.WriteFile(path, []byte(existing), 0600); err != nil {
				test.Fatal(err)
			}
		}
		if err := writeInstalledConfig(root, fixtureIdentity, "", ""); err != nil {
			test.Fatal(err)
		}
		data, err := root.ReadFile(path)
		if err != nil || manual && string(data) != existing || !manual && strings.TrimSpace(string(data)) != `{"auto_join":true}` {
			test.Fatal("new install missing opt-in or existing file modified", err)
		}
		info, err := root.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
			test.Fatal("insecure fleet configuration")
		}
	}
}

func TestFleetPXEProvisioning(test *testing.T) {
	pin, ticket := strings.Repeat("a", 64), strings.Repeat("b", 64)
	const mac = "02:11:22:aa:bb:cc"
	boot := fetchCmd + " BOOTIF=01-02-11-22-AA-BB-CC"
	manager := " cloudos.manager=" + pin
	join := " cloudos.join=" + ticket
	for _, scenario := range []struct{ cmdline, mac, pin, ticket string }{
		{boot + manager + join, mac, pin, ticket},
		{boot + manager, mac, pin, ""},
		{boot + join, mac, "", ""},
		{boot + manager + join + join, mac, pin, ""},
		{boot + manager + manager + join, mac, "", ""},
		{boot + manager + " cloudos.join=" + strings.ToUpper(ticket), mac, pin, ""},
		{boot + manager + " cloudos.join=abc", mac, pin, ""},
		{boot + " cloudos.manager=" + strings.ToUpper(pin) + join, mac, "", ""},
		{fetchCmd + manager + join, "", pin, ""},
		{boot + " BOOTIF=01-02-11-22-aa-bb-cc" + manager + join, "", pin, ""},
		{strings.Replace(boot, "01-02-", "01-ff-", 1) + manager + join, "", pin, ""},
		{strings.Replace(boot, "ip=dhcp", "ip=none", 1) + manager + join, "", "", ""},
		{"boot=live" + manager + join, "", "", ""},
	} {
		root, err := os.OpenRoot(test.TempDir())
		if err != nil {
			test.Fatal(err)
		}
		defer root.Close()
		if err := writeInstalledConfig(root, fixtureIdentity, "", scenario.cmdline); err != nil {
			test.Fatal(err)
		}
		data, err := root.ReadFile("etc/tci/cloudos-fleet.json")
		var got map[string]any
		if err != nil || json.Unmarshal(data, &got) != nil || got["auto_join"] != true {
			test.Fatal("missing auto-join configuration")
		}
		delete(got, "auto_join")
		for field, want := range map[string]string{"mac": scenario.mac, "manager_pin": scenario.pin, "join_ticket": scenario.ticket} {
			if value, present := got[field]; present != (want != "") || present && value != want {
				test.Fatalf("unexpected PXE field %s", field)
			}
			delete(got, field)
		}
		if len(got) != 0 {
			test.Fatal("unexpected permissions or credentials")
		}
	}
}

func TestFleetPXESourceToInstalledRoot(test *testing.T) {
	pin, ticket := strings.Repeat("1", 64), strings.Repeat("2", 64)
	cmdline := fetchCmd + " BOOTIF=01-02-11-22-aa-bb-cc cloudos.manager=" + pin + " cloudos.join=" + ticket
	medium := mountEntry{ID: 32, Number: "0:31"}
	backing := loopFile{path: fetchMedium + "/live/filesystem.squashfs", mountID: 32, device: "0:31", inode: 101, readOnly: true}
	target := installTarget{InstallPreview: InstallPreview{SourceRoot: PXEInstallSource(cmdline, fetchMounts)}, sourceDisks: backing.ramIdentity(medium)}
	read := func(path string) ([]byte, error) {
		if path != "/proc/cmdline" {
			test.Fatal("unexpected installation input")
		}
		return []byte(cmdline), nil
	}
	line, err := target.fleetCmdline(read)
	if err != nil || line != cmdline {
		test.Fatal("verified PXE input lost")
	}
	root, err := os.OpenRoot(test.TempDir())
	if err != nil {
		test.Fatal(err)
	}
	defer root.Close()
	if err := writeInstalledConfig(root, fixtureIdentity, "", line); err != nil {
		test.Fatal(err)
	}
	var cfg fleetConfig
	data, err := root.ReadFile("etc/tci/cloudos-fleet.json")
	if err != nil || json.Unmarshal(data, &cfg) != nil || !cfg.AutoJoin || cfg.ManagerPin != pin || cfg.JoinTicket != ticket || cfg.MAC != "02:11:22:aa:bb:cc" {
		test.Fatal("PXE identity missing from target")
	}
	for _, path := range []string{"etc/fstab", registrationRelative} {
		data, err := root.ReadFile(path)
		if err != nil || strings.Contains(string(data), ticket) {
			test.Fatal("unexpected ticket outside fleet configuration")
		}
	}
	cmdline = strings.Replace(cmdline, "ip=dhcp", "ip=none", 1)
	if line, err := target.fleetCmdline(read); err == nil || line != "" || strings.Contains(err.Error(), ticket) {
		test.Fatal("unverified boot input accepted or disclosed")
	}
	target.sourceDisks = "8:1"
	if line, err := target.fleetCmdline(func(string) ([]byte, error) {
		test.Fatal("non-PXE source inspected kernel parameters")
		return nil, nil
	}); err != nil || line != "" {
		test.Fatal("ordinary install obtained PXE parameters")
	}
}
