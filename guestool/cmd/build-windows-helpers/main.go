package main

import (
	"crypto/sha256"
	"debug/buildinfo"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "build-windows-helpers:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	flags := flag.NewFlagSet("build-windows-helpers", flag.ContinueOnError)
	out := flags.String("out", "", "new output directory")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *out == "" || flags.NArg() != 0 {
		return errors.New("usage: build-windows-helpers -out <new-dir>")
	}
	destination := filepath.Clean(*out)
	if _, err := os.Lstat(destination); err == nil {
		return fmt.Errorf("output already exists: %s", destination)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	stage, err := os.MkdirTemp(filepath.Dir(destination), ".windows-helpers-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)

	for _, name := range []string{"cloudos-guest-repair", "cloudos-datamount"} {
		if err := buildHelper(name, filepath.Join(stage, name+".exe")); err != nil {
			return err
		}
	}
	docsRoot := os.Getenv("CLOUDOS_DOCS_DIR")
	if docsRoot == "" {
		docsRoot = "E:/CloudOS-docs"
	}
	type payloadFile struct {
		name      string
		localPath string
		docRel    string
	}
	files := []payloadFile{
		{"install.ps1", "cmd/cloudos-guest-repair/install.ps1", ""},
		{"repair.md", "cmd/cloudos-guest-repair/README.md", "guestool/cmd/cloudos-guest-repair/README.md"},
		{"datamount.md", "cmd/cloudos-datamount/README.md", "guestool/cmd/cloudos-datamount/README.md"},
	}
	for _, entry := range files {
		source := entry.localPath
		if _, statErr := os.Stat(source); statErr != nil && entry.docRel != "" {
			source = filepath.Join(docsRoot, filepath.FromSlash(entry.docRel))
		}
		data, err := os.ReadFile(source)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(stage, entry.name), data, 0644); err != nil {
			return err
		}
	}
	entries, err := os.ReadDir(stage)
	if err != nil {
		return err
	}
	var sums strings.Builder
	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join(stage, entry.Name()))
		if err != nil {
			return err
		}
		fmt.Fprintf(&sums, "%x  %s\n", sha256.Sum256(data), entry.Name())
	}
	if err := os.WriteFile(filepath.Join(stage, "SHA256SUMS"), []byte(sums.String()), 0644); err != nil {
		return err
	}
	return os.Rename(stage, destination)
}

func buildHelper(name, path string) error {
	command := exec.Command("go", "build", "-trimpath", "-buildvcs=false", "-mod=readonly", "-o", path, "./cmd/"+name)
	command.Env = append(os.Environ(), "GOOS=windows", "GOARCH=amd64", "CGO_ENABLED=0", "GOWORK=off",
		"GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off", "GOFLAGS=")
	command.Stderr = os.Stderr
	if err := command.Run(); err != nil {
		return fmt.Errorf("build %s: %w", name, err)
	}
	info, err := buildinfo.ReadFile(path)
	if err != nil {
		return err
	}
	settings := make(map[string]string)
	for _, setting := range info.Settings {
		settings[setting.Key] = setting.Value
	}
	if info.Path != "clouddesktop/guestool/cmd/"+name || settings["GOOS"] != "windows" || settings["GOARCH"] != "amd64" {
		return fmt.Errorf("unexpected build for %s: %s (%s/%s)", name, info.Path, settings["GOOS"], settings["GOARCH"])
	}
	return nil
}
