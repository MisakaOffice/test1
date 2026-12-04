package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	cloudosruntime "clouddesktop/guestool/internal/runtime"
)

type Config struct {
	ServerURL        string        `json:"server_url"`
	TerminalID       int64         `json:"terminal_id"`
	TerminalToken    string        `json:"terminal_token"`
	Name             string        `json:"name"`
	Hostname         string        `json:"hostname"`
	AgentMode        string        `json:"agent_mode"`
	CacheDir         string        `json:"cache_dir"`
	LogDir           string        `json:"log_dir"`
	RuntimePartition string        `json:"runtime_partition"`
	EFIPartition     string        `json:"efi_partition"`
	PollInterval     time.Duration `json:"-"`
}

func LoadConfig(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	var config Config
	if err := json.Unmarshal(data, &config); err != nil {
		return Config{}, fmt.Errorf("decode agent config: %w", err)
	}
	if strings.TrimSpace(config.ServerURL) == "" {
		return Config{}, errors.New("server_url is required")
	}
	if config.CacheDir == "" {
		config.CacheDir = "/tci/cache"
	}
	if config.LogDir == "" {
		config.LogDir = "/tci/logs"
	}
	if config.PollInterval <= 0 {
		config.PollInterval = 5 * time.Second
	}
	return config, nil
}

type Service struct {
	config Config
	client *Client
}

func NewService(config Config) *Service {
	client := NewClient(config.ServerURL)
	client.SetToken(config.TerminalToken)
	return &Service{config: config, client: client}
}

func Run(ctx context.Context, config Config) error {
	if err := os.MkdirAll(config.CacheDir, 0o755); err != nil {
		return fmt.Errorf("create cache directory: %w", err)
	}
	if err := os.MkdirAll(config.LogDir, 0o755); err != nil {
		return fmt.Errorf("create log directory: %w", err)
	}
	return NewService(config).Run(ctx)
}

func RunFromConfig(path string) error {
	config, err := LoadConfig(path)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return Run(ctx, config)
}

func (service *Service) Run(ctx context.Context) error {
	if service.config.PollInterval <= 0 {
		service.config.PollInterval = 5 * time.Second
	}
	ticker := time.NewTicker(service.config.PollInterval)
	defer ticker.Stop()
	for {
		if err := service.runCycle(ctx); err != nil && !errors.Is(err, context.Canceled) {
			log.Printf("cloudos agent cycle failed: %v", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

func (service *Service) runCycle(ctx context.Context) error {
	if err := service.client.Heartbeat(HeartbeatRequest{Status: "online_cloudos", CurrentSystem: "cloudos"}); err != nil {
		return fmt.Errorf("heartbeat: %w", err)
	}
	tasks, err := service.client.Tasks()
	if err != nil {
		return fmt.Errorf("tasks: %w", err)
	}
	for _, task := range tasks {
		if err := service.executeTask(ctx, task); err != nil {
			log.Printf("task %d failed: %v", task.ID, err)
		}
	}
	return nil
}

func (service *Service) executeTask(ctx context.Context, task Task) error {
	payload, err := decodeTaskPayload(task)
	if err != nil {
		return service.reportFailure(task, "INVALID_TASK_PAYLOAD", err)
	}
	if err := service.executeRuntimeOperation(ctx, task, payload); err != nil {
		return service.reportFailure(task, runtimeErrorCode(err), err)
	}
	for _, stage := range StagesForTask(task) {
		if stage.Stage == "native-boot-required" && payload.MaterializationMode == "disk" && payload.ChildVHDX == "" {
			return service.reportFailure(task, "NATIVE_BOOT_REQUIRED", errors.New("child_vhdx is required before native boot"))
		}
		status := stage.Status
		if status == "" {
			status = "running"
		}
		if err := service.client.ReportProgress(task.ID, TaskProgressRequest{Status: status, Progress: stage.Progress, Stage: stage.Stage, Message: fmt.Sprintf("%s %s", task.Type, stage.Stage)}); err != nil {
			return err
		}
	}
	return nil
}

func (service *Service) executeRuntimeOperation(ctx context.Context, task Task, payload DiskTaskPayload) error {
	switch task.Type {
	case "predownload_image":
		var input struct {
			ImageVersionID string `json:"image_version_id"`
			SHA256         string `json:"sha256"`
			OutputPath     string `json:"output_path"`
		}
		if err := json.Unmarshal([]byte(task.PayloadJSON), &input); err != nil || input.ImageVersionID == "" {
			return errors.New("image_version_id is required")
		}
		output := input.OutputPath
		if output == "" {
			output = filepath.Join(service.config.CacheDir, "image-version-"+input.ImageVersionID+".qcow2")
		}
		_, err := cloudosruntime.DownloadImage(ctx, cloudosruntime.DownloadRequest{ServerURL: service.config.ServerURL, Token: service.config.TerminalToken, VersionID: input.ImageVersionID, Output: output, SHA256: input.SHA256})
		return err
	case "restore_system", "apply_system_template":
		if payload.ImagePath == "" || payload.TargetDisk.Path == "" {
			return errors.New("image_path and target_disk.path are required for Go disk materialization")
		}
		_, err := cloudosruntime.MaterializeQCOW2(ctx, cloudosruntime.MaterializeRequest{
			ImagePath: payload.ImagePath, TargetDisk: payload.TargetDisk.Path,
			ConfirmTargetDisk: payload.TargetDisk.Path, BootMode: "UEFI",
			DryRun:           true,
			AllowDestructive: false,
		})
		return err
	case "enter_cloudos", "reboot", "shutdown", "create_snapshot", "restore_snapshot":
		return nil
	default:
		return fmt.Errorf("unsupported cloudos task: %s", task.Type)
	}
}

func runtimeErrorCode(err error) string {
	var typed *cloudosruntime.Error
	if errors.As(err, &typed) && typed.Code != "" {
		return typed.Code
	}
	return "runtime-operation-failed"
}

func (service *Service) reportFailure(task Task, code string, err error) error {
	return service.client.ReportProgress(task.ID, FailureProgress(task.Type, code, err.Error()))
}

func decodeTaskPayload(task Task) (DiskTaskPayload, error) {
	if task.PayloadJSON == "" {
		return DiskTaskPayload{MaterializationMode: "disk"}, nil
	}
	var payload DiskTaskPayload
	if err := json.Unmarshal([]byte(task.PayloadJSON), &payload); err != nil {
		return payload, err
	}
	if payload.MaterializationMode == "" {
		payload.MaterializationMode = "disk"
	}
	return payload, nil
}

func ConfigPath() string {
	if path := os.Getenv("CONFIG_PATH"); path != "" {
		return path
	}
	return filepath.FromSlash("/etc/tci/cloudos-agent.json")
}
