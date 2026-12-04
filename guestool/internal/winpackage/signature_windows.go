package winpackage

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

var sdkVersion = regexp.MustCompile(`^10\.0\.[0-9]{1,8}\.[0-9]{1,8}$`)

func verifySignature(ctx context.Context, files packageFiles) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	system := systemPath
	tool, err := findSignTool(ctx, system)
	if err != nil {
		return err
	}
	defer tool.Close()
	stage, err := newSignatureStage()
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	return verifyCatalog(ctx, stage, files, func(path string, file *os.File) error {
		return verifyMicrosoftSignature(system, path, file, catalogPublisher)
	}, func(ctx context.Context, args ...string) error {
		return runSignTool(ctx, tool.Name(), system, args...)
	})
}

func findSignTool(ctx context.Context, system string) (*os.File, error) {
	if !localWindowsPath(system) {
		return nil, fmt.Errorf("%w: cannot locate the Windows system directory", errSignatureUnavailable)
	}
	versionKey := `SOFTWARE\Microsoft\Windows\CurrentVersion`
	programDirs := []string{
		machineRegistryString(versionKey, "ProgramFilesDir (x86)"),
		machineRegistryString(versionKey, "ProgramFilesDir"),
	}
	arch := "x64"
	if machineRegistryString(`SYSTEM\CurrentControlSet\Control\Session Manager\Environment`, "PROCESSOR_ARCHITECTURE") == "ARM64" {
		arch = "arm64"
	}
	for _, programDir := range programDirs {
		if !localWindowsPath(programDir) || filepath.Dir(programDir) != filepath.VolumeName(programDir)+`\` ||
			(!strings.EqualFold(filepath.Base(programDir), "Program Files") && !strings.EqualFold(filepath.Base(programDir), "Program Files (x86)")) {
			continue
		}
		bin := filepath.Join(programDir, "Windows Kits", "10", "bin")
		if !unlinkedWindowsPath(bin) {
			continue
		}
		entries, err := os.ReadDir(bin)
		if err != nil {
			continue
		}
		for _, entry := range slices.Backward(entries) {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if !entry.IsDir() || !sdkVersion.MatchString(entry.Name()) {
				continue
			}
			path := filepath.Join(bin, entry.Name(), arch, "signtool.exe")
			if !unlinkedWindowsPath(path) {
				continue
			}
			file, err := lockedRegularFile(path)
			if err != nil {
				continue
			}
			if err := verifyMicrosoftSignature(system, path, file, sdkPublisher); err == nil && hasOriginalFilename(system, path, "SignTool.exe") {
				return file, nil
			}
			file.Close()
		}
	}
	return nil, fmt.Errorf("%w: no Microsoft-signed signtool.exe in the system Windows SDK directories", errSignatureUnavailable)
}

func verifyCatalog(ctx context.Context, stage string, files packageFiles, trust func(string, *os.File) error, run func(context.Context, ...string) error) error {
	var paths [len(packageEntries)]string
	var locks [len(packageEntries)]*os.File
	for index, item := range packageEntries {
		if err := ctx.Err(); err != nil {
			return err
		}
		paths[index] = filepath.Join(stage, item.name)
		file, err := stagePackageFile(paths[index], files[index])
		if err != nil {
			return fmt.Errorf("stage %s for verification: %w", item.name, err)
		}
		locks[index] = file
		defer file.Close()
	}
	if err := trust(paths[2], locks[2]); err != nil {
		return fmt.Errorf("%s: %w", catName, err)
	}
	for _, member := range paths[:2] {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := run(ctx, "verify", "/kp", "/c", paths[2], member); err != nil {
			return fmt.Errorf("%s: %w", filepath.Base(member), err)
		}
	}
	return nil
}

func runSignTool(ctx context.Context, path, system string, args ...string) error {
	if !localWindowsPath(path) || !localWindowsPath(system) {
		return fmt.Errorf("%w: verifier must use an absolute local path", errSignatureUnavailable)
	}
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Dir = filepath.Dir(path)
	cmd.Env = []string{
		"PATH=" + system,
		"SystemRoot=" + filepath.Dir(system),
		"WINDIR=" + filepath.Dir(system),
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	err := cmd.Run()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if code := exit.ExitCode(); code == 1 || code == 2 {
			return fmt.Errorf("%w: SignTool exit code %d", errSignatureRejected, code)
		}
		return fmt.Errorf("%w: unexpected SignTool exit code %d", errSignatureUnavailable, exit.ExitCode())
	}
	if err != nil {
		return fmt.Errorf("%w: cannot start SignTool: %w", errSignatureUnavailable, err)
	}
	return nil
}

func machineRegistryString(keyName, valueName string) string {
	key, _ := syscall.UTF16PtrFromString(keyName)
	value, _ := syscall.UTF16PtrFromString(valueName)
	var handle syscall.Handle
	if err := syscall.RegOpenKeyEx(syscall.HKEY_LOCAL_MACHINE, key, 0, syscall.KEY_QUERY_VALUE|syscall.KEY_WOW64_64KEY, &handle); err != nil {
		return ""
	}
	defer syscall.RegCloseKey(handle)
	var kind uint32
	data := make([]byte, 8192)
	size := uint32(len(data))
	if err := syscall.RegQueryValueEx(handle, value, nil, &kind, &data[0], &size); err != nil || kind != syscall.REG_SZ || size%2 != 0 {
		return ""
	}
	return decodeWindowsPath(data[:size])
}
