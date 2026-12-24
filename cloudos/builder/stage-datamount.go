package main

import (
	"bytes"
	"crypto/sha256"
	"debug/buildinfo"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: stage-datamount <repository> <rootfs>")
		os.Exit(2)
	}
	if err := stageDataMount(os.Args[1], os.Getenv("CLOUDOS_WINDOWS_HELPERS"), os.Args[2]); err != nil {
		fmt.Fprintln(os.Stderr, "stage-datamount:", err)
		os.Exit(1)
	}
}

func verifiedFile(bundle, name string, sums []byte) ([]byte, error) {
	path := filepath.Join(bundle, name)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return nil, fmt.Errorf("expected a regular file: %s", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	want := fmt.Sprintf("%x  %s", sha256.Sum256(data), name)
	matches := 0
	for _, line := range strings.Split(string(sums), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if strings.HasSuffix(line, "  "+name) {
			if line != want {
				return nil, fmt.Errorf("checksum mismatch for %s", name)
			}
			matches++
		}
	}
	if matches != 1 {
		return nil, fmt.Errorf("expected one SHA256SUMS entry for %s", name)
	}
	return data, nil
}

func stageDataMount(repo, bundle, root string) error {
	const name = "cloudos-datamount.exe"
	var program, manual []byte
	var err error
	if bundle == "" {
		dir, err := os.MkdirTemp("", "cloudos-datamount-*")
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		output := filepath.Join(dir, name)
		source := filepath.Join(repo, "guestool")
		command := exec.Command("go", "-C", source, "build", "-trimpath", "-buildvcs=false", "-mod=readonly", "-o", output, "./cmd/cloudos-datamount")
		command.Env = append(os.Environ(), "GOOS=windows", "GOARCH=amd64", "CGO_ENABLED=0", "GOWORK=off", "GOFLAGS=", "GOPROXY=off")
		command.Stderr = os.Stderr
		if err := command.Run(); err != nil {
			return fmt.Errorf("build Windows personal-disk helper: %w", err)
		}
		program, err = os.ReadFile(output)
		if err != nil {
			return err
		}
		manualPath := filepath.Join(source, "cmd", "cloudos-datamount", "README.md")
		if _, statErr := os.Stat(manualPath); statErr != nil {
			docsRoot := os.Getenv("CLOUDOS_DOCS_DIR")
			if docsRoot == "" {
				docsRoot = "E:/CloudOS-docs"
			}
			manualPath = filepath.Join(docsRoot, "guestool", "cmd", "cloudos-datamount", "README.md")
		}
		manual, err = os.ReadFile(manualPath)
		if err != nil {
			return err
		}
	} else {
		sums, err := os.ReadFile(filepath.Join(bundle, "SHA256SUMS"))
		if err != nil {
			return err
		}
		program, err = verifiedFile(bundle, name, sums)
		if err != nil {
			return err
		}
		manual, err = verifiedFile(bundle, "datamount.md", sums)
		if err != nil {
			return err
		}
	}
	info, err := buildinfo.Read(bytes.NewReader(program))
	if err != nil || info.Path != "clouddesktop/guestool/cmd/cloudos-datamount" {
		return fmt.Errorf("unexpected Go program in %s", name)
	}
	settings := make(map[string]string)
	for _, setting := range info.Settings {
		settings[setting.Key] = setting.Value
	}
	if settings["GOOS"] != "windows" || settings["GOARCH"] != "amd64" || settings["CGO_ENABLED"] != "0" {
		return fmt.Errorf("unexpected build target for %s", name)
	}
	for relative, data := range map[string][]byte{
		"usr/local/share/cloudos/windows/" + name:  program,
		"usr/local/share/doc/cloudos/datamount.md": manual,
	} {
		path := filepath.Join(root, relative)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			return err
		}
		if err := os.WriteFile(path, data, 0644); err != nil {
			return err
		}
	}
	return nil
}
