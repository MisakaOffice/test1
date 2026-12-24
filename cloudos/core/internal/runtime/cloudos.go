package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

type DownloadRequest struct {
	ServerURL string
	Token     string
	VersionID string
	Output    string
	SHA256    string
}

type DownloadResult struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
}

type MaterializeRequest struct {
	ImagePath         string
	TargetDisk        string
	ConfirmTargetDisk string
	BootMode          string
	DryRun            bool
	AllowDestructive  bool
}

type MaterializeResult struct {
	Status      string         `json:"status"`
	Message     string         `json:"message"`
	ImagePath   string         `json:"image_path"`
	TargetDisk  string         `json:"target_disk"`
	ImageSHA256 string         `json:"image_sha256"`
	VirtualSize uint64         `json:"virtual_size"`
	BootEntry   *UEFIBootEntry `json:"boot_entry,omitempty"`
}

func MaterializeQCOW2(ctx context.Context, request MaterializeRequest) (MaterializeResult, error) {
	if request.ImagePath == "" || request.TargetDisk == "" || request.ConfirmTargetDisk == "" {
		return MaterializeResult{}, &Error{Code: "target-disk-required", Operation: "materialize", Err: errors.New("image, target disk, and confirmation are required")}
	}
	if filepath.Clean(request.TargetDisk) != filepath.Clean(request.ConfirmTargetDisk) {
		return MaterializeResult{}, &Error{Code: "target-disk-not-confirmed", Operation: "materialize", Err: errors.New("target disk confirmation does not match")}
	}
	if request.BootMode == "" {
		request.BootMode = "UEFI"
	}
	if request.BootMode != "UEFI" {
		return MaterializeResult{}, &Error{Code: "boot-mode-unsupported", Operation: "materialize", Err: errors.New("only UEFI is supported")}
	}
	if err := requireUEFIFirmware(); err != nil {
		return MaterializeResult{}, err
	}
	info, err := InspectQCOW2(ctx, request.ImagePath)
	if err != nil {
		return MaterializeResult{}, err
	}
	if info.VirtualSize == 0 {
		return MaterializeResult{}, &Error{Code: "image-not-full-disk", Operation: "materialize", Path: request.ImagePath, Err: errors.New("image virtual size is zero")}
	}
	runner := newDiskRunner()
	if err := validateTargetDisk(ctx, runner, request.TargetDisk, info.VirtualSize, "materialize"); err != nil {
		return MaterializeResult{}, err
	}
	digest, err := sha256File(request.ImagePath)
	if err != nil {
		return MaterializeResult{}, err
	}
	result := MaterializeResult{Status: "dry-run", Message: "预检通过，未写入目标磁盘", ImagePath: request.ImagePath, TargetDisk: request.TargetDisk, ImageSHA256: digest, VirtualSize: info.VirtualSize}
	if request.DryRun {
		return result, nil
	}
	if !request.AllowDestructive {
		return MaterializeResult{}, &Error{Code: "destructive-confirmation-required", Operation: "materialize", Path: request.TargetDisk, Err: errors.New("allow destructive must be true")}
	}
	if err := writeImageToDisk(ctx, runner, request.ImagePath, request.TargetDisk, "materialize"); err != nil {
		return MaterializeResult{}, err
	}
	entry, err := ConfigureWindowsUEFIBoot(ctx, runner, request.TargetDisk)
	if err != nil {
		return MaterializeResult{}, err
	}
	result.BootEntry = &entry
	result.Status = "success"
	result.Message = "镜像已物化到目标磁盘，重启后将直接从本地磁盘启动 Windows"
	return result, nil
}

func DownloadImage(ctx context.Context, request DownloadRequest) (DownloadResult, error) {
	if request.ServerURL == "" || request.Token == "" || request.VersionID == "" || request.Output == "" {
		return DownloadResult{}, &Error{Code: "invalid-request", Operation: "download image", Err: errors.New("server URL, token, version ID, and output are required")}
	}
	partial := request.Output + ".part"
	var offset int64
	if info, err := os.Stat(partial); err == nil {
		offset = info.Size()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(request.ServerURL, "/")+"/api/agent/images/"+request.VersionID+"/download", nil)
	if err != nil {
		return DownloadResult{}, err
	}
	req.Header.Set("Authorization", "Bearer "+request.Token)
	if offset > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return DownloadResult{}, err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return DownloadResult{}, fmt.Errorf("image download returned %s", res.Status)
	}
	if offset > 0 && res.StatusCode != http.StatusPartialContent {
		offset = 0
		if err := os.Truncate(partial, 0); err != nil {
			return DownloadResult{}, err
		}
	}
	file, err := os.OpenFile(partial, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return DownloadResult{}, err
	}
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		file.Close()
		return DownloadResult{}, err
	}
	if _, err := io.Copy(file, res.Body); err != nil {
		file.Close()
		return DownloadResult{}, err
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return DownloadResult{}, err
	}
	if err := file.Close(); err != nil {
		return DownloadResult{}, err
	}
	digest, err := sha256File(partial)
	if err != nil {
		return DownloadResult{}, err
	}
	if request.SHA256 != "" && !strings.EqualFold(request.SHA256, digest) {
		return DownloadResult{}, &Error{Code: "checksum-mismatch", Operation: "download image", Path: partial, Err: fmt.Errorf("expected %s, got %s", request.SHA256, digest)}
	}
	if err := os.Rename(partial, request.Output); err != nil {
		return DownloadResult{}, err
	}
	info, err := os.Stat(request.Output)
	if err != nil {
		return DownloadResult{}, err
	}
	return DownloadResult{Path: request.Output, SHA256: digest, Bytes: info.Size()}, nil
}

type SystemRecord struct {
	ID                  string `json:"id"`
	Name                string `json:"name"`
	OSType              string `json:"os_type"`
	BootMode            string `json:"boot_mode"`
	MaterializationMode string `json:"materialization_mode"`
	ImagePath           string `json:"image_path"`
	SHA256              string `json:"sha256"`
	ImportedAt          string `json:"imported_at"`
}

type BootMenuRequest struct {
	SystemsDir string
	SelectID   string
	TargetDisk string
	DryRun     bool
}

type BootMenuResult struct {
	Systems  []SystemRecord `json:"systems"`
	Selected *SystemRecord  `json:"selected,omitempty"`
	Action   string         `json:"action"`
}

func BootMenu(ctx context.Context, request BootMenuRequest) (BootMenuResult, error) {
	_ = ctx
	systems, err := ListSystems(request.SystemsDir)
	if err != nil {
		return BootMenuResult{}, err
	}
	result := BootMenuResult{Systems: systems, Action: "choose-system"}
	if request.SelectID == "" {
		if len(systems) == 1 {
			request.SelectID = systems[0].ID
		} else {
			return result, nil
		}
	}
	for index := range systems {
		if systems[index].ID != request.SelectID {
			continue
		}
		selected := systems[index]
		result.Selected = &selected
		result.Action = "selected"
		if selected.MaterializationMode != "" && selected.MaterializationMode != "disk" {
			return result, &Error{Code: "materialization-mode-unsupported", Operation: "boot menu", Err: fmt.Errorf("system %q uses unsupported mode %q", selected.ID, selected.MaterializationMode)}
		}
		if request.TargetDisk == "" {
			return result, nil
		}
		if _, err := MaterializeQCOW2(ctx, MaterializeRequest{ImagePath: selected.ImagePath, TargetDisk: request.TargetDisk, ConfirmTargetDisk: request.TargetDisk, BootMode: selected.BootMode, DryRun: true}); err != nil {
			return result, err
		}
		return result, nil
	}
	return result, &Error{Code: "system-not-found", Operation: "boot menu", Err: fmt.Errorf("system %q not found", request.SelectID)}
}

type ImportSystemRequest struct {
	SourceQCOW2         string
	SystemsDir          string
	SystemID            string
	SystemName          string
	OSType              string
	BootMode            string
	MaterializationMode string
	SHA256              string
	SetCurrent          bool
}

var safeSystemID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

func ImportQCOW2System(ctx context.Context, request ImportSystemRequest) (SystemRecord, error) {
	if request.SystemID == "" {
		request.SystemID = strings.TrimSuffix(filepath.Base(request.SourceQCOW2), filepath.Ext(request.SourceQCOW2))
	}
	if !safeSystemID.MatchString(request.SystemID) || request.SourceQCOW2 == "" || request.SystemsDir == "" {
		return SystemRecord{}, &Error{Code: "invalid-request", Operation: "import system", Err: errors.New("invalid source, systems directory, or system ID")}
	}
	if request.SystemName == "" {
		request.SystemName = request.SystemID
	}
	if request.OSType == "" {
		request.OSType = "windows"
	}
	if request.BootMode == "" {
		request.BootMode = "UEFI"
	}
	if request.MaterializationMode == "" {
		request.MaterializationMode = "disk"
	}
	if request.MaterializationMode != "disk" {
		return SystemRecord{}, &Error{Code: "materialization-mode-unsupported", Operation: "import system", Err: fmt.Errorf("materialization mode %q is not supported; Windows images are materialized to a physical disk", request.MaterializationMode)}
	}
	repository, err := filepath.Abs(request.SystemsDir)
	if err != nil {
		return SystemRecord{}, err
	}
	if err := os.MkdirAll(repository, 0o755); err != nil {
		return SystemRecord{}, err
	}
	staged, err := os.MkdirTemp(repository, ".import-")
	if err != nil {
		return SystemRecord{}, err
	}
	defer os.RemoveAll(staged)
	stagedImage := filepath.Join(staged, importMediaImageFile)
	source, err := os.Open(request.SourceQCOW2)
	if err != nil {
		return SystemRecord{}, err
	}
	defer source.Close()
	digest, err := stageImportMediaImage(ctx, source, request.SourceQCOW2, stagedImage)
	if err != nil {
		return SystemRecord{}, err
	}
	if request.SHA256 != "" && !strings.EqualFold(request.SHA256, digest) {
		return SystemRecord{}, &Error{Code: "checksum-mismatch", Operation: "import system", Err: errors.New("source checksum mismatch")}
	}
	if err := validateImportMediaQCOW2(ctx, stagedImage, imageRunner); err != nil {
		return SystemRecord{}, err
	}
	dir := filepath.Join(repository, request.SystemID)
	target := filepath.Join(dir, importMediaImageFile)
	record := SystemRecord{ID: request.SystemID, Name: request.SystemName, OSType: request.OSType, BootMode: request.BootMode, MaterializationMode: request.MaterializationMode, ImagePath: target, SHA256: digest, ImportedAt: time.Now().UTC().Format(time.RFC3339Nano)}
	data, _ := json.MarshalIndent(record, "", "  ")
	if err := writeFileAtomic(filepath.Join(staged, "system.json"), append(data, '\n')); err != nil {
		return SystemRecord{}, err
	}
	if err := ctx.Err(); err != nil {
		return SystemRecord{}, err
	}
	if err := publishImportMediaDirectory(staged, dir); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return SystemRecord{}, err
		}
		record, err = existingImportMediaSystem(ctx, dir, record)
		if err != nil {
			return SystemRecord{}, &Error{Code: "system-conflict", Operation: "import system", Path: dir, Err: err}
		}
	}
	if request.SetCurrent {
		if err := writeFileAtomic(filepath.Join(request.SystemsDir, "current-system"), []byte(request.SystemID+"\n")); err != nil {
			return SystemRecord{}, err
		}
	}
	return record, nil
}

func ListSystems(systemsDir string) ([]SystemRecord, error) {
	entries, err := os.ReadDir(systemsDir)
	if err != nil {
		return nil, err
	}
	result := make([]SystemRecord, 0)
	for _, entry := range entries {
		if !entry.IsDir() || !safeSystemID.MatchString(entry.Name()) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(systemsDir, entry.Name(), "system.json"))
		if err != nil {
			continue
		}
		var record SystemRecord
		if json.Unmarshal(data, &record) == nil {
			result = append(result, record)
		}
	}
	return result, nil
}
