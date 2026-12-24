package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"clouddesktop/guestool/internal/inventory"
	"clouddesktop/shared/autojoin"
	"clouddesktop/shared/discovery"
	"clouddesktop/shared/fleet"
)

type Config struct {
	path                        string
	state                       *externalState
	AutoJoin                    bool           `json:"auto_join,omitempty"`
	JoinSecret                  string         `json:"join_secret,omitempty"`
	ServerPin                   string         `json:"server_pin,omitempty"`
	StateDir                    string         `json:"state_dir,omitempty"`
	PowerReceipts               []powerReceipt `json:"power_receipts,omitempty"`
	EnrollmentToken             string         `json:"enrollment_token,omitempty"`
	InstanceID                  string         `json:"instance_id,omitempty"`
	AllowReturn                 bool           `json:"allow_return"`
	CloudOSDefaultBootConfirmed bool           `json:"cloudos_default_boot_confirmed"`
	DeviceMAC                   string         `json:"device_mac,omitempty"`
	AllowPower                  bool           `json:"allow_power"`
	AllowDiscovery              bool           `json:"allow_discovery"`
	DiscoveryInterface          string         `json:"discovery_interface,omitempty"`
	Group                       string         `json:"-"`
	ServerURL                   string         `json:"server_url"`
	TerminalID                  int64          `json:"terminal_id"`
	TerminalToken               string         `json:"terminal_token"`
	Name                        string         `json:"name"`
	Hostname                    string         `json:"hostname"`
	MAC                         string         `json:"mac"`
	IP                          string         `json:"ip"`
	AgentMode                   string         `json:"agent_mode"`
	PollInterval                time.Duration  `json:"-"`
}

func LoadConfig(path string) (Config, error) {
	return loadConfig(path, machineUUID)
}

func loadConfig(path string, machine func() (string, error)) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	var config Config
	if err := json.Unmarshal(data, &config); err != nil {
		return Config{}, errors.New("invalid agent configuration JSON")
	}
	config.ServerURL = strings.TrimSpace(config.ServerURL)
	config.TerminalToken = strings.TrimSpace(config.TerminalToken)
	config.EnrollmentToken = strings.TrimSpace(config.EnrollmentToken)
	config.InstanceID = strings.TrimSpace(config.InstanceID)
	if config.InstanceID != "" && !validInstance(config.InstanceID) {
		return Config{}, errors.New("invalid guest instance_id")
	}
	config.DiscoveryInterface = strings.TrimSpace(config.DiscoveryInterface)
	if config.AllowDiscovery && config.DiscoveryInterface == "" {
		return Config{}, errors.New("allow_discovery requires discovery_interface")
	}
	config.path = path
	if err := config.validateConnection(); err != nil {
		return Config{}, err
	}
	if config.TerminalToken != "" && !validToken(config.TerminalToken) {
		return Config{}, errors.New("invalid terminal credential")
	}
	if config.AgentMode != "" && config.AgentMode != "guest" {
		return Config{}, errors.New("agent_mode must be guest")
	}
	config.AgentMode = "guest"
	config.PollInterval = 5 * time.Second
	if config.StateDir != "" {
		if err := config.loadExternal(machine, data); err != nil {
			return Config{}, err
		}
	}
	return config, nil
}

type receipt struct {
	taskID int64
	result TaskProgressRequest
}

type Service struct {
	taskWait     bool
	join         func(context.Context, autojoin.Request, string) (autojoin.Binding, error)
	find         func(context.Context, string) (string, error)
	waiting      bool
	power        func(Task, bool) TaskProgressRequest
	cycle        sync.Mutex
	local        localState
	sample       func(context.Context, string, string) (fleet.Inventory, fleet.Metrics)
	readBootID   func() (string, error)
	boot         string
	handoff      string
	inventory    fleet.Inventory
	metrics      fleet.Metrics
	lastError    string
	seen         map[int64]struct{}
	order        []int64
	needsSave    bool
	storageReady bool
	config       Config
	client       *Client
	pending      []receipt
}

func NewService(config Config) *Service {
	if config.PollInterval <= 0 {
		config.PollInterval = 5 * time.Second
	}
	client := NewClient(config.ServerURL)
	if config.ServerPin == "" && !config.AutoJoin {
		client.SetToken(config.TerminalToken)
	} else if config.TerminalToken != "" {
		pinned, err := config.pinnedClient()
		if err == nil {
			client = pinned
		} else {
			client = NewClient("")
		}
	}
	sampler := &inventory.Sampler{}
	return &Service{config: config, client: client, power: powerTask, sample: sampler.Sample, readBootID: bootID, join: autojoin.Join, find: autojoin.Find}
}

func Run(ctx context.Context, config Config) error {
	return NewService(config).Run(ctx)
}

func RunFromConfig(path string) error {
	if runtime.GOOS == "linux" && path == linuxConfigPath {
		if err := ensureInitialConfig(path); err != nil {
			return err
		}
	}
	config, err := LoadConfig(path)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return Run(ctx, config)
}

func (service *Service) Run(ctx context.Context) error {
	if ctx.Err() != nil {
		return nil
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	service.publishStatus(false)
	interval := service.config.PollInterval
	var ipcErr error
	var workers sync.WaitGroup
	if config := service.config; config.AllowDiscovery {
		workers.Go(func() { config.runDiscovery(ctx, discovery.ServeGuestool) })
	}
	if service.config.path != "" {
		workers.Go(func() {
			ipcErr = service.serveIPC(ctx)
			cancel()
		})
	}
	for ctx.Err() == nil {
		if err := service.runCycle(ctx); err == nil && service.taskWait {
			continue
		}
		select {
		case <-ctx.Done():
		case <-time.After(interval):
		}
	}
	workers.Wait()
	if errors.Is(ipcErr, context.Canceled) {
		return nil
	}
	return ipcErr
}

func (config Config) runDiscovery(ctx context.Context, serve func(context.Context, string) error) {
	if !config.AllowDiscovery || config.DiscoveryInterface == "" {
		return
	}
	for ctx.Err() == nil {
		if err := serve(ctx, config.DiscoveryInterface); err == nil || ctx.Err() != nil {
			return
		}
		log.Print("guestool: discovery unavailable on configured interface; retrying in 30s")
		select {
		case <-ctx.Done():
			return
		case <-time.After(30 * time.Second):
		}
	}
}

func (service *Service) runCycle(ctx context.Context) (err error) {
	service.cycle.Lock()
	defer service.cycle.Unlock()
	service.taskWait = false
	phase := "registration"
	online := false
	service.waiting = false
	defer func() {
		service.lastError = ""
		if err != nil && ctx.Err() == nil {
			service.lastError = phase + " failed"
			log.Printf("guestool: %s", service.lastError)
		}
		service.publishStatus(online)
	}()
	config := &service.config
	if config.StateDir != "" {
		phase = "private identity"
		if err := config.verifyExternal(); err != nil {
			service.handoff = ""
			return err
		}
		phase = "registration"
	}
	endpoint := config.ServerURL
	preferred := config.DeviceMAC
	if preferred == "" {
		preferred = config.MAC
	}
	if preferred != "" || config.TerminalToken == "" && config.EnrollmentToken == "" {
		endpoint = ""
	}
	service.inventory, service.metrics = service.sample(ctx, endpoint, preferred)
	if err := service.checkDevice(); err != nil {
		service.handoff = ""
		return err
	}
	if config.IP != "" {
		service.inventory.IP = config.IP
	}
	if config.MAC != "" && config.InstanceID == "" && !config.AutoJoin {
		service.inventory.MAC = config.MAC
	}
	if config.Hostname != "" {
		service.inventory.Hostname = config.Hostname
	}
	if config.Name == "" {
		config.Name = service.inventory.Hostname
	}
	if config.AutoJoin && config.TerminalToken == "" {
		phase = "automatic enrollment"
		if err := service.enroll(ctx); err != nil || service.waiting {
			return err
		}
	}
	if config.TerminalToken == "" && config.EnrollmentToken == "" && config.path != "" {
		return nil
	}
	boot, err := service.readBootID()
	if err != nil || boot == "" {
		service.handoff = ""
		return errors.New("cannot determine OS boot session")
	}
	if boot != service.boot {
		service.boot, service.handoff = boot, ""
	}
	if service.config.TerminalToken == "" {
		if err := service.register(ctx); err != nil {
			return fmt.Errorf("register: %w", err)
		}
	}
	if service.needsSave {
		phase = "credential storage"
		if err := saveConfig(service.config); err != nil {
			return errors.New("cannot persist terminal identity")
		}
		service.needsSave = false
	}
	phase = "heartbeat"
	beat := guestHeartbeat(runtime.GOOS, service.inventory.IP)
	beat.InstanceID, beat.BootID, beat.Capabilities = config.InstanceID, boot, service.capabilities()
	beat.Handoff, service.handoff = service.handoff, ""
	beat.Inventory, beat.Metrics = service.inventory, service.metrics
	var reply heartbeatResponse
	if err := service.client.post(ctx, "/api/agent/heartbeat", beat, &reply); err != nil {
		if config.ServerPin != "" && errors.Is(err, errConnection) && ctx.Err() == nil {
			service.rediscover(ctx)
		}
		return fmt.Errorf("heartbeat: %w", err)
	}
	if reply.TerminalID != 0 {
		if reply.TerminalID < 0 || config.TerminalID != 0 && config.TerminalID != reply.TerminalID {
			return errors.New("unexpected heartbeat identity")
		}
		config.TerminalID = reply.TerminalID
	}
	if reply.Handoff != "" {
		if len(reply.Handoff) > 64 || !validToken(reply.Handoff) {
			return errors.New("invalid heartbeat challenge")
		}
		service.handoff = reply.Handoff
	}
	if reply.Name != "" {
		config.Name = reply.Name
	}
	if reply.Group != nil {
		config.Group = *reply.Group
	}
	online = true
	phase = "reporting"
	service.pending = append(service.pending, service.drainLocal()...)
	if err := service.flushReceipts(ctx); err != nil {
		return err
	}
	phase = "task polling"
	client := service.client
	service.taskWait = reply.TaskWait && reply.Handoff == ""
	if service.taskWait {
		service.publishStatus(true)
		service.cycle.Unlock()
	}
	tasks, err := client.tasks(ctx, boot, service.taskWait)
	if service.taskWait {
		service.cycle.Lock()
		if client != service.client {
			online = false
			return nil
		}
	}
	if err != nil {
		return fmt.Errorf("tasks: %w", err)
	}
	for _, task := range tasks {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if task.ID <= 0 || task.TerminalID != 0 && task.TerminalID != config.TerminalID {
			continue
		}
		if _, duplicate := service.seen[task.ID]; duplicate {
			continue
		}
		result, immediate := service.dispatch(task)
		service.remember(task.ID)
		if immediate {
			service.recordResult(task, result)
			service.pending = append(service.pending, receipt{task.ID, result})
		}
	}
	phase = "reporting"
	return service.flushReceipts(ctx)
}

func (service *Service) remember(id int64) {
	if service.seen == nil {
		service.seen = make(map[int64]struct{})
	}
	if len(service.order) >= 4096 {
		delete(service.seen, service.order[0])
		service.order = service.order[1:]
	}
	service.seen[id] = struct{}{}
	service.order = append(service.order, id)
}

func (service *Service) dispatch(task Task) (TaskProgressRequest, bool) {
	switch task.Type {
	case "notify", "assist":
		return service.localTask(task)
	case "shutdown", "reboot", "cancel_shutdown", "enter_cloudos":
		return service.dispatchPower(task), true
	default:
		return rejectTask(task), true
	}
}

type powerReceipt struct {
	ID     int64               `json:"id"`
	Result TaskProgressRequest `json:"result"`
}

func (service *Service) dispatchPower(task Task) TaskProgressRequest {
	config := &service.config
	for _, previous := range config.PowerReceipts {
		if previous.ID == task.ID {
			return previous.Result
		}
	}
	if task.Type == "enter_cloudos" && (!service.canReturn() || task.ID <= 0 || task.TerminalID != config.TerminalID) {
		return FailureProgress(task.Type, "UNSUPPORTED_TASK", "return to CloudOS is not authorized for this binding")
	}
	if !service.canPower() {
		return powerTask(task, false)
	}
	if _, err := powerDelay(task); err != nil {
		return FailureProgress(task.Type, "INVALID_TASK_PAYLOAD", "invalid power payload")
	}
	previous := config.PowerReceipts
	interrupted := FailureProgress(task.Type, "POWER_UNCONFIRMED", "interrupted action; outcome unknown, not repeated")
	config.PowerReceipts = append([]powerReceipt{{task.ID, interrupted}}, previous[:min(len(previous), 127)]...)
	if err := saveConfig(*config); err != nil {
		config.PowerReceipts = previous
		return FailureProgress(task.Type, "STORAGE_ERROR", "could not persist power task")
	}
	action := task
	if task.Type == "enter_cloudos" {
		action.Type = "reboot"
	}
	result := service.power(action, true)
	if task.Type == "enter_cloudos" && result.Status != "failed" {
		if result.Status != "scheduled" {
			result = interrupted
		} else {
			result = TaskProgressRequest{Status: "scheduled", Stage: "scheduled", Message: "OS scheduled reboot; CloudOS startup unverified"}
		}
	}
	config.PowerReceipts[0].Result = result
	service.needsSave = saveConfig(*config) != nil
	return result
}

func guestHeartbeat(system, ip string) HeartbeatRequest {
	return HeartbeatRequest{Status: "online_guest", CurrentSystem: system, IP: ip}
}

func (service *Service) register(ctx context.Context) error {
	config := &service.config
	if strings.TrimSpace(config.EnrollmentToken) == "" || config.path == "" {
		return errors.New("registration requires enrollment_token and a writable configuration")
	}
	address := canonicalMAC(service.inventory.MAC)
	if address == "" {
		return errors.New("registration requires a valid mac or an active network adapter")
	}
	service.inventory.MAC = address
	code := config.EnrollmentToken
	if config.StateDir != "" {
		if err := config.consumePair(); err != nil {
			return err
		}
		config.EnrollmentToken = ""
	} else if !service.storageReady {
		if err := saveConfig(*config); err != nil {
			return errors.New("cannot prepare private credential storage")
		}
		service.storageReady = true
	}
	result, err := service.client.Register(ctx, RegisterRequest{
		InstanceID:      config.InstanceID,
		CurrentSystem:   runtime.GOOS,
		EnrollmentToken: code,
		Inventory:       service.inventory,
		CPU:             service.inventory.CPU,
		Memory:          int64(service.inventory.MemoryBytes),
		DiskSize:        int64(service.inventory.DiskBytes),
		AgentMode:       "guest",
		MAC:             address,
		Hostname:        service.inventory.Hostname,
		Name:            config.Name,
		IP:              service.inventory.IP,
	})
	if err != nil {
		return err
	}
	config.TerminalID, config.TerminalToken = result.TerminalID, result.Token
	service.handoff = ""
	config.MAC = address
	config.EnrollmentToken = ""
	service.needsSave = true
	return nil
}

func (service *Service) flushReceipts(ctx context.Context) error {
	for len(service.pending) > 0 {
		report := service.pending[0]
		if err := service.client.ReportProgress(ctx, report.taskID, report.result); err != nil {
			if !errors.Is(err, responseStatus(http.StatusNotFound)) && !errors.Is(err, responseStatus(http.StatusConflict)) {
				return fmt.Errorf("report task %d: %w", report.taskID, err)
			}
		}
		service.pending = service.pending[1:]
	}
	return nil
}

func rejectTask(task Task) TaskProgressRequest {
	if task.PayloadJSON != "" {
		if err := json.Unmarshal([]byte(task.PayloadJSON), &struct{}{}); err != nil {
			return FailureProgress(task.Type, "INVALID_TASK_PAYLOAD", err.Error())
		}
	}
	switch task.Type {
	case "install_cloudos", "capture_image", "predownload_image", "restore_system", "apply_system_template", "create_snapshot", "restore_snapshot":
		return FailureProgress(task.Type, "UNSUPPORTED_TASK", "Guestool does not perform image or offline disk operations")
	case "collect_logs", "register_terminal":
		return FailureProgress(task.Type, "TASK_NOT_IMPLEMENTED", "Guestool has no executor for this task")
	default:
		return FailureProgress(task.Type, "UNSUPPORTED_TASK", "unknown task type")
	}
}

func ConfigPath() string {
	if path := os.Getenv("CONFIG_PATH"); path != "" {
		return path
	}
	if runtime.GOOS == "windows" {
		root := os.Getenv("ProgramData")
		if root == "" {
			root = `C:\ProgramData`
		}
		return filepath.Join(root, "TCI", "Guestool", "agent.json")
	}
	return linuxConfigPath
}
