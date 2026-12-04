package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFactoryProfileFilesystemBoundary(t *testing.T) {
	dir := t.TempDir()
	profile := filepath.Join(dir, "factory-native.json")
	if err := os.WriteFile(profile, []byte(factoryProfileFixture), 0600); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() != 0 {
		if _, err := readRegisteredConfigData(profile); err == nil {
			t.Fatal("accepted profile owned by a non-root user")
		}
		return
	}
	if err := trustDesktopDir(dir); err != nil {
		t.Skipf("root fixture requires protected temporary directory ancestors: %v", err)
	}
	if data, err := readRegisteredConfigData(profile); err != nil || string(data) != factoryProfileFixture {
		t.Fatalf("root-owned profile was not accepted: %v", err)
	}
	for _, mode := range []os.FileMode{0644, 0660} {
		if err := os.Chmod(profile, mode); err != nil {
			t.Fatal(err)
		}
		if _, err := readRegisteredConfigData(profile); err == nil {
			t.Fatalf("accepted root profile with mode %o", mode)
		}
	}
	if err := os.Chmod(profile, 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.json")
	if err := os.Symlink(profile, link); err != nil {
		t.Fatal(err)
	}
	if _, err := readRegisteredConfigData(link); err == nil {
		t.Fatal("accepted a symlink registration")
	}
	if err := os.Link(profile, filepath.Join(dir, "hardlink.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := readRegisteredConfigData(profile); err == nil {
		t.Fatal("accepted a multiply linked registration")
	}
}

func TestFactoryBrokenSymlinkNeverMeansAbsent(t *testing.T) {
	dir := t.TempDir()
	if err := os.Symlink(filepath.Join(dir, "missing"), filepath.Join(dir, filepath.Base(factoryNativeConfigPath))); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, filepath.Base(volumeConfigPath)), nil, 0600); err != nil {
		t.Fatal(err)
	}
	selected, err := selectDesktopRegistration(func(path string) (os.FileInfo, error) {
		return os.Lstat(filepath.Join(dir, filepath.Base(path)))
	})
	if selected != "" || err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("conflicting registration was ignored: %q, %v", selected, err)
	}
}

func TestFactoryHelperOutputDoesNotSilentlyAcceptTruncation(t *testing.T) {
	var output factoryHelperOutput
	input := []byte(strings.Repeat("x", maxFactoryHelperOutput+1))
	if count, err := output.Write(input); err != nil || count != len(input) || output.text.Len() != maxFactoryHelperOutput || !output.truncated {
		t.Fatalf("helper output was not bounded: bytes=%d truncated=%t write=%d err=%v", output.text.Len(), output.truncated, count, err)
	}
}

func TestFactoryHelperProtocolPinsExecutableAcrossPathReplacement(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "helper")
	const capable = `#!/bin/sh
case "$1" in
protocol) printf '%s\n' '` + factoryProtocolFixture + `' ;;
restore-v2) printf '%s\n' 'pinned-v2' ;;
*) exit 2 ;;
esac
`
	const legacy = `#!/bin/sh
case "$1" in
restore|keep) printf '%s\n' 'legacy mutation' ;;
*) exit 2 ;;
esac
`
	if err := os.WriteFile(path, []byte(capable), 0700); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() != 0 {
		if file, err := openFactoryNativeHelper(path); err == nil {
			file.Close()
			t.Fatal("accepted helper owned by a non-root user")
		}
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	replacement := filepath.Join(dir, "replacement")
	if err := os.WriteFile(replacement, []byte(legacy), 0700); err != nil {
		t.Fatal(err)
	}
	data, err := runFactoryHelperProtocol("restore", func(verb string) ([]byte, error) {
		output, err := executeFactoryNativeHelper(context.Background(), file, verb)
		if err == nil && verb == "protocol" {
			err = os.Rename(replacement, path)
		}
		return output, err
	})
	if err != nil || string(data) != "pinned-v2\n" {
		t.Fatalf("handoff did not execute the probed file: %q, %v", data, err)
	}
	legacyFile, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer legacyFile.Close()
	data, err = runFactoryHelperProtocol("restore", func(verb string) ([]byte, error) {
		if verb != "protocol" {
			t.Fatalf("legacy helper reached a handoff command: %s", verb)
		}
		return executeFactoryNativeHelper(context.Background(), legacyFile, verb)
	})
	if err == nil || len(data) != 0 {
		t.Fatalf("legacy helper passed preflight: %q, %v", data, err)
	}
}
