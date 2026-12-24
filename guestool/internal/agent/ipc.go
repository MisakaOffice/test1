package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"clouddesktop/guestool/internal/localipc"
	"clouddesktop/shared/fleet"
)

const historyLimit = 64

type localState struct {
	mu       sync.Mutex
	snapshot fleet.LocalStatus
	outbox   []receipt
}

type ipcHandler struct {
	*localState
	apply func(fleet.Settings) error
}

func (handler ipcHandler) Configure(settings fleet.Settings) error {
	return handler.apply(settings)
}

func (service *Service) serveIPC(ctx context.Context) error {
	return localipc.Serve(ctx, ipcHandler{&service.local, service.applySettings})
}

func (state *localState) Status() fleet.LocalStatus {
	state.mu.Lock()
	defer state.mu.Unlock()
	status := state.snapshot
	status.Tasks = slices.Clone(status.Tasks)
	status.Logs = slices.Clone(status.Logs)
	return status
}

func (service *Service) resetLocal() {
	state := &service.local
	state.mu.Lock()
	defer state.mu.Unlock()
	state.snapshot = fleet.LocalStatus{}
	state.outbox = nil
}

func (service *Service) publicText(text string) string {
	for _, token := range []string{service.config.TerminalToken, service.config.EnrollmentToken, service.config.JoinSecret, service.handoff} {
		if token != "" && strings.Contains(text, token) {
			return "[redacted]"
		}
	}
	return text
}

func (service *Service) publishStatus(online bool) {
	state := &service.local
	state.mu.Lock()
	defer state.mu.Unlock()
	status := &state.snapshot
	config := service.config
	lastSeen := status.Terminal.LastSeen
	if online {
		lastSeen = time.Now().UTC()
	}
	lastError := service.publicText(service.lastError)
	if lastError != status.LastError && lastError != "" {
		state.log("agent cycle failed")
	}
	if online != status.Terminal.Online {
		state.log(fmt.Sprintf("online=%t", online))
	}
	status.Terminal = fleet.Terminal{
		ID: config.TerminalID, Name: service.publicText(config.Name), Group: service.publicText(config.Group),
		Inventory: service.inventory, Metrics: service.metrics, Online: online, LastSeen: lastSeen,
	}
	if config.AutoJoin && !online {
		switch {
		case service.waiting:
			status.Terminal.LANStatus = "等待管理端批准"
		case config.TerminalToken == "":
			status.Terminal.LANStatus = "正在发现管理端"
		default:
			status.Terminal.LANStatus = "正在重连已绑定管理端"
		}
	}
	status.ServerURL = ""
	if trustedServer(config.ServerURL) {
		status.ServerURL = service.publicText(config.ServerURL)
	}
	status.AllowPower = config.AllowPower
	status.LastError = lastError
}

func (state *localState) log(message string) {
	line := time.Now().UTC().Format(time.RFC3339) + " " + message
	state.snapshot.Logs = append([]string{line}, state.snapshot.Logs[:min(len(state.snapshot.Logs), historyLimit-1)]...)
}

func (state *localState) store(task fleet.Task) {
	tasks := state.snapshot.Tasks
	if index := slices.IndexFunc(tasks, func(item fleet.Task) bool { return item.ID == task.ID }); index >= 0 {
		tasks = slices.Delete(tasks, index, index+1)
	}
	task.UpdatedAt = time.Now().UTC()
	if task.CreatedAt.IsZero() {
		task.CreatedAt = task.UpdatedAt
	}
	tasks = append([]fleet.Task{task}, tasks...)
	if len(tasks) > historyLimit {
		for index := len(tasks) - 1; index >= 0; index-- {
			if !activeAssist(tasks[index]) {
				tasks = slices.Delete(tasks, index, index+1)
				break
			}
		}
	}
	state.snapshot.Tasks = tasks
	state.log(fmt.Sprintf("#%d %s %s", task.ID, task.Type, task.Status))
}

func activeAssist(task fleet.Task) bool {
	return task.Type == "assist" && (task.Status == "running" || task.Status == "opened")
}

func (service *Service) localTask(task Task) (TaskProgressRequest, bool) {
	var payload *fleet.Payload
	decoder := json.NewDecoder(strings.NewReader(task.PayloadJSON))
	decoder.DisallowUnknownFields()
	if task.ID <= 0 || (task.Type != "assist" && task.Type != "notify") ||
		decoder.Decode(&payload) != nil || payload == nil || decoder.Decode(new(any)) != io.EOF || payload.DelaySeconds != 0 ||
		len(payload.Message) > 4096 || strings.IndexFunc(payload.Message, unicode.IsControl) >= 0 ||
		(task.Type == "notify" && strings.TrimSpace(payload.Message) == "") {
		return FailureProgress("local", "INVALID_TASK_PAYLOAD", "invalid local task"), true
	}
	state := &service.local
	state.mu.Lock()
	defer state.mu.Unlock()
	active := 0
	for _, item := range state.snapshot.Tasks {
		if item.ID == task.ID {
			return TaskProgressRequest{}, false
		}
		if activeAssist(item) {
			active++
		}
	}
	result := TaskProgressRequest{Status: "success", Progress: 100, Stage: "delivered", Message: "notification available on local desktop"}
	if task.Type == "assist" {
		if active >= historyLimit/2 {
			return FailureProgress("assist", "QUEUE_FULL", "local assistance queue full"), true
		}
		result = TaskProgressRequest{Status: "running", Stage: "waiting", Message: "waiting for local user decision"}
	}
	payload.Message = service.publicText(payload.Message)
	state.store(fleet.Task{ID: task.ID, TerminalID: service.config.TerminalID, Type: task.Type, Payload: *payload,
		Status: result.Status, Progress: result.Progress, Message: result.Message})
	return result, true
}

func (service *Service) recordResult(task Task, result TaskProgressRequest) {
	state := &service.local
	state.mu.Lock()
	defer state.mu.Unlock()
	if slices.ContainsFunc(state.snapshot.Tasks, func(item fleet.Task) bool { return item.ID == task.ID }) {
		return
	}
	kind := task.Type
	switch kind {
	case "notify", "assist", "shutdown", "reboot", "cancel_shutdown", "enter_cloudos":
	default:
		kind = "unsupported"
	}
	message := service.publicText(result.Message)
	if result.Status == "failed" {
		message = result.ErrorCode
	}
	var payload fleet.Payload
	if result.Status == "scheduled" {
		payload.DelaySeconds, _ = powerDelay(task)
	}
	state.store(fleet.Task{ID: task.ID, TerminalID: service.config.TerminalID, Type: kind, Payload: payload,
		Status: result.Status, Progress: result.Progress, Message: message})
}

func (state *localState) Respond(id int64, decision string) error {
	state.mu.Lock()
	defer state.mu.Unlock()
	for _, task := range state.snapshot.Tasks {
		if task.ID != id || !activeAssist(task) {
			continue
		}
		switch {
		case task.Status == "running" && decision == "accept":
			task.Status, task.Message = "opened", "local assistance application opened; session unverified"
		case task.Status == "running" && decision == "reject":
			task.Status, task.Message = "rejected", "local user rejected assistance"
		case task.Status == "opened" && decision == "end":
			task.Status, task.Message = "ended", "local user marked assistance ended"
		default:
			return localipc.ErrDecision
		}
		task.Progress = 100
		state.store(task)
		state.outbox = append(state.outbox, receipt{taskID: id, result: TaskProgressRequest{
			Status: task.Status, Stage: task.Status, Progress: task.Progress, Message: task.Message,
		}})
		return nil
	}
	return localipc.ErrDecision
}

func (service *Service) drainLocal() []receipt {
	state := &service.local
	state.mu.Lock()
	defer state.mu.Unlock()
	queue := state.outbox
	state.outbox = nil
	return queue
}
