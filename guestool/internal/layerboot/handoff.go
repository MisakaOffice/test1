package layerboot

import (
	"bytes"
	"crypto/sha256"
	"debug/pe"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var partitionID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
var pathPart = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9_.-]*$`)

type BundleRequest struct {
	Output, Loader, Volume, Directory, Image, TrialESP string
}

type StageResult struct {
	Status       string `json:"status"`
	Directory    string `json:"bundle_dir"`
	LoaderSHA256 string `json:"loader_sha256"`
	BootNext     bool   `json:"boot_next"`
	WindowsReady bool   `json:"windows_ready"`
	TrialESP     string `json:"dedicated_trial_esp,omitempty"`
}

func validPart(value string) bool {
	return len(value) <= 255 && pathPart.MatchString(value) && !strings.HasSuffix(value, ".")
}

func Config(volume, directory, image string) ([]byte, error) {
	volume = strings.ToLower(volume)
	if !partitionID.MatchString(volume) || volume == "00000000-0000-0000-0000-000000000000" {
		return nil, errors.New("image volume must be a nonzero GPT partition GUID")
	}
	if !strings.HasPrefix(directory, `\`) || len(directory) > 255 || !validPart(image) || !strings.HasSuffix(image, ".qcow2") {
		return nil, errors.New("invalid EFI directory or qcow2 basename")
	}
	for _, part := range strings.Split(directory[1:], `\`) {
		if !validPart(part) {
			return nil, errors.New("EFI directory must have unambiguous ASCII components")
		}
	}
	return []byte("protocol=1\nvolume=" + volume + "\ndir=" + directory + "\nimage=" + image + "\n"), nil
}

func loaderBytes(name string) ([]byte, error) {
	info, err := os.Lstat(name)
	if err != nil {
		return nil, err
	}
	const maxSize = 8 << 20
	if !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > maxSize {
		return nil, errors.New("loader must be a regular EFI application of at most 8 MiB")
	}
	file, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil, errors.New("loader changed during validation")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxSize+1))
	if err != nil || int64(len(data)) != info.Size() {
		return nil, errors.New("incomplete or changing EFI application")
	}
	image, err := pe.NewFile(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("invalid EFI application: %w", err)
	}
	defer image.Close()
	header, ok := image.OptionalHeader.(*pe.OptionalHeader64)
	if !ok || image.Machine != pe.IMAGE_FILE_MACHINE_AMD64 || header.Subsystem != pe.IMAGE_SUBSYSTEM_EFI_APPLICATION || header.AddressOfEntryPoint == 0 {
		return nil, errors.New("expected an x64 PE32+ EFI application")
	}
	return data, nil
}

func ValidateLoader(path string) error {
	_, err := loaderBytes(path)
	return err
}

func writeNewFile(path string, data []byte) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(data)
	return errors.Join(writeErr, file.Sync(), file.Close())
}

func Stage(request BundleRequest) (StageResult, error) {
	config, err := Config(request.Volume, request.Directory, request.Image)
	if err != nil {
		return StageResult{}, err
	}
	trialESP := strings.ToLower(request.TrialESP)
	if trialESP != "" && (!partitionID.MatchString(trialESP) || trialESP == "00000000-0000-0000-0000-000000000000" || strings.EqualFold(trialESP, request.Volume)) {
		return StageResult{}, errors.New("trial ESP must be a separate, nonzero GPT partition GUID")
	}
	loader, err := loaderBytes(request.Loader)
	if err != nil {
		return StageResult{}, err
	}
	if !filepath.IsAbs(request.Output) || filepath.Clean(request.Output) != request.Output {
		return StageResult{}, errors.New("bundle output must be a new absolute directory")
	}
	for parent := filepath.Dir(request.Output); ; parent = filepath.Dir(parent) {
		entry, err := os.Lstat(parent)
		if err != nil || !entry.IsDir() || entry.Mode()&os.ModeSymlink != 0 {
			return StageResult{}, errors.New("bundle parent must exist and must not contain symlinks")
		}
		if parent == filepath.Dir(parent) {
			break
		}
	}
	if err = os.Mkdir(request.Output, 0700); err != nil {
		return StageResult{}, fmt.Errorf("reserve new bundle directory: %w", err)
	}
	staging, err := os.MkdirTemp(request.Output, ".staging-")
	if err != nil {
		_ = os.Remove(request.Output)
		return StageResult{}, err
	}
	complete := false
	defer func() {
		_ = os.RemoveAll(staging)
		if !complete {
			_ = os.Remove(request.Output)
		}
	}()
	appDir := filepath.Join(staging, "CloudOS")
	if err := os.Mkdir(appDir, 0700); err != nil {
		return StageResult{}, err
	}
	if err := writeNewFile(filepath.Join(appDir, "CloudOSLayer.efi"), loader); err != nil {
		return StageResult{}, err
	}
	if err := writeNewFile(filepath.Join(appDir, "layerboot.cfg"), config); err != nil {
		return StageResult{}, err
	}
	if trialESP != "" {
		directory := filepath.Join(staging, "BOOT")
		if err := os.Mkdir(directory, 0700); err != nil {
			return StageResult{}, err
		}
		if err := writeNewFile(filepath.Join(directory, "BOOTX64.EFI"), loader); err != nil {
			return StageResult{}, err
		}
	}
	if err := os.Rename(staging, filepath.Join(request.Output, "EFI")); err != nil {
		return StageResult{}, err
	}
	complete = true
	sum := sha256.Sum256(loader)
	return StageResult{Status: "staged", Directory: request.Output, LoaderSHA256: hex.EncodeToString(sum[:]), TrialESP: trialESP}, nil
}
