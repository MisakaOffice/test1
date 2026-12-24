package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"
)

func powerDelay(task Task) (int, error) {
	invalid := errors.New("invalid power payload")
	dec := json.NewDecoder(strings.NewReader(task.PayloadJSON))
	if start, err := dec.Token(); err != nil || start != json.Delim('{') {
		return 0, invalid
	}
	delay := 0
	if dec.More() {
		key, err := dec.Token()
		var value *int
		if err != nil || key != "delay_seconds" || dec.Decode(&value) != nil || value == nil {
			return 0, invalid
		}
		delay = *value
	}
	if end, err := dec.Token(); err != nil || end != json.Delim('}') || dec.Decode(new(any)) != io.EOF {
		return 0, invalid
	}
	switch task.Type {
	case "cancel_shutdown":
		if delay == 0 {
			return 0, nil
		}
	case "enter_cloudos":
		if delay == 60 {
			return delay, nil
		}
	case "shutdown", "reboot":
		if delay >= 60 && delay <= 3600 && delay%60 == 0 {
			return delay, nil
		}
	}
	return 0, invalid
}

func powerTask(task Task, enabled bool) TaskProgressRequest {
	if !enabled || task.Type == "enter_cloudos" {
		return FailureProgress(task.Type, "POWER_DISABLED", "local policy disables power tasks")
	}
	delay, err := powerDelay(task)
	if err != nil {
		return FailureProgress(task.Type, "INVALID_TASK_PAYLOAD", err.Error())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	var command *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		args := []string{"/a"}
		if delay > 0 {
			action := "/s"
			if task.Type == "reboot" {
				action = "/r"
			}
			args = []string{action, "/t", strconv.Itoa(delay), "/c", "CloudOS: 请保存工作，计算机即将关机或重启。"}
		}
		command = exec.CommandContext(ctx, `C:\Windows\System32\shutdown.exe`, args...)
	case "linux":
		args := []string{"-c"}
		if delay > 0 {
			action := "-P"
			if task.Type == "reboot" {
				action = "-r"
			}
			args = []string{action, "+" + strconv.Itoa(delay/60), "CloudOS: save your work now"}
		}
		command = exec.CommandContext(ctx, "/usr/sbin/shutdown", args...)
	default:
		return FailureProgress(task.Type, "UNSUPPORTED_TASK", "unsupported OS")
	}
	if err := command.Run(); err != nil {
		return FailureProgress(task.Type, "POWER_FAILED", err.Error())
	}
	if delay == 0 {
		return TaskProgressRequest{Status: "success", Progress: 100, Stage: "cancelled", Message: "OS accepted cancellation"}
	}
	return TaskProgressRequest{Status: "scheduled", Stage: "scheduled", Message: "OS scheduled power action; completion unverified"}
}
