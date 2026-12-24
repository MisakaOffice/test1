package main

import (
	"crypto/sha256"
	"debug/buildinfo"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFixture(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0644); err != nil {
		t.Fatal(err)
	}
}

func fixture(t *testing.T) {
	t.Helper()
	t.Chdir(t.TempDir())
	writeFixture(t, "go.mod", "module clouddesktop/guestool\n\ngo 1.26\n")
	for _, name := range []string{"cloudos-guest-repair", "cloudos-datamount"} {
		writeFixture(t, "cmd/"+name+"/main_windows_amd64.go", "package main\nfunc main() {}\n")
	}
	writeFixture(t, "manuals/repair.md", "cloudos-guest-repair\r\n")
	writeFixture(t, "manuals/datamount.md", "cloudos-datamount\r\n")
	writeFixture(t, "cmd/cloudos-guest-repair/install.ps1", "# repair only\r\n")
	writeFixture(t, "cmd/cloudos-datamount/install.ps1", "wrong installer")
	writeFixture(t, "cmd/cloudos-guest-repair/config.json", "not for distribution")
	writeFixture(t, "install.ps1", "wrong installer")
	t.Setenv("GOWORK", filepath.Join(t.TempDir(), "missing.work"))
	t.Setenv("GOOS", "linux")
	t.Setenv("GOARCH", "arm64")
	t.Setenv("CGO_ENABLED", "1")
}

func TestOfflineBundle(t *testing.T) {
	fixture(t)
	const out = "new helpers"
	if err := run([]string{"-out", out}); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(out)
	if err != nil || len(entries) != 6 {
		t.Fatalf("unexpected bundle: %v, %v", entries, err)
	}
	contents := map[string]string{
		"install.ps1":  "# repair only\r\n",
		"repair.md":    "cloudos-guest-repair\r\n",
		"datamount.md": "cloudos-datamount\r\n",
	}
	var sums strings.Builder
	for _, name := range []string{"cloudos-datamount.exe", "cloudos-guest-repair.exe", "datamount.md", "install.ps1", "repair.md"} {
		path := filepath.Join(out, name)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if expected, ok := contents[name]; ok {
			if string(data) != expected {
				t.Fatalf("wrong source or changed bytes for %s", name)
			}
		} else {
			info, err := buildinfo.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			settings := map[string]string{}
			for _, setting := range info.Settings {
				settings[setting.Key] = setting.Value
			}
			if info.Path != "clouddesktop/guestool/cmd/"+strings.TrimSuffix(name, ".exe") || settings["GOOS"] != "windows" || settings["GOARCH"] != "amd64" || settings["CGO_ENABLED"] != "0" || settings["-trimpath"] != "true" {
				t.Fatalf("unexpected build info: %v", info)
			}
		}
		fmt.Fprintf(&sums, "%x  %s\n", sha256.Sum256(data), name)
	}
	manifest, err := os.ReadFile(filepath.Join(out, "SHA256SUMS"))
	if err != nil || string(manifest) != sums.String() {
		t.Fatalf("invalid checksums: %q, %v", manifest, err)
	}
}

func TestRequiresNewOutput(t *testing.T) {
	fixture(t)
	writeFixture(t, "existing/marker", "keep")
	if err := os.Mkdir("empty", 0755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{nil, {"-out", ""}, {"-out", "new", "extra"}, {"-out", "existing"}, {"-out", "empty"}, {"-out", "existing/marker"}} {
		if err := run(args); err == nil {
			t.Fatalf("accepted %q", args)
		}
	}
	if data, err := os.ReadFile("existing/marker"); err != nil || string(data) != "keep" {
		t.Fatalf("existing output changed: %q, %v", data, err)
	}
}

func TestFailureLeavesNoBundle(t *testing.T) {
	for _, reason := range []string{"compile", "wrong package"} {
		t.Run(reason, func(t *testing.T) {
			fixture(t)
			if reason == "compile" {
				writeFixture(t, "cmd/cloudos-datamount/main_windows_amd64.go", "package main\nfunc main() { missing() }\n")
			} else {
				writeFixture(t, "go.mod", "module unexpected/module\n\ngo 1.26\n")
			}
			parent := t.TempDir()
			if err := run([]string{"-out", filepath.Join(parent, "out")}); err == nil {
				t.Fatal("expected failure")
			}
			if entries, err := os.ReadDir(parent); err != nil || len(entries) != 0 {
				t.Fatalf("left partial output: %v, %v", entries, err)
			}
		})
	}
}
