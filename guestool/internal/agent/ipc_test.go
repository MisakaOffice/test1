package agent

import (
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestLocalAssistanceRequiresExplicitDecision(test *testing.T) {
	service := &Service{}
	task := Task{ID: 42, Type: "assist", PayloadJSON: `{"message":"Help desk"}`}
	if result, immediate := service.localTask(task); !immediate || result.Status != "running" || len(service.drainLocal()) != 0 {
		test.Fatal("assistance must report only waiting for local consent")
	} else {
		service.recordResult(task, result)
	}
	state := &service.local
	before := state.Status()
	if len(before.Tasks) != 1 || before.Tasks[0].Status != "running" || before.Tasks[0].Payload.Message != "Help desk" {
		test.Fatal("missing assistance request")
	}
	if state.Respond(42, "end") == nil || state.Respond(43, "accept") == nil || state.Respond(42, "run") == nil {
		test.Fatal("invalid transition")
	}
	var winners atomic.Int32
	var workers sync.WaitGroup
	for range 32 {
		workers.Go(func() {
			if state.Respond(42, "accept") == nil {
				winners.Add(1)
			}
		})
	}
	workers.Wait()
	if winners.Load() != 1 || before.Tasks[0].Status != "running" || state.Status().Tasks[0].Status != "opened" {
		test.Fatal("duplicate decision or aliased snapshot")
	}
	if state.Respond(42, "reject") == nil || state.Respond(42, "end") != nil || state.Respond(42, "end") == nil {
		test.Fatal("bad opened transition")
	}
	queue := service.drainLocal()
	if len(queue) != 2 || queue[0].taskID != 42 || queue[0].result.Status != "opened" || queue[1].result.Status != "ended" || len(service.drainLocal()) != 0 {
		test.Fatal("receipts lost or repeated")
	}
	if !strings.Contains(queue[0].result.Message, "local") || strings.Contains(queue[0].result.Message, "connected") {
		test.Fatal("accept must describe only opening the local application")
	}
}

func TestLocalTaskHistoryAndReset(test *testing.T) {
	service := &Service{}
	request := Task{ID: 1, Type: "assist", PayloadJSON: `{}`}
	service.localTask(request)
	service.localTask(request)
	if len(service.local.Status().Tasks) != 1 {
		test.Fatal("duplicate assistance")
	}
	for id := int64(2); id <= 150; id++ {
		task := Task{ID: id, Type: "notify", PayloadJSON: `{"message":"notice"}`}
		result, immediate := service.localTask(task)
		if !immediate || result.Status != "success" {
			test.Fatal("missing notification result")
		}
		service.recordResult(task, result)
	}
	status := service.local.Status()
	if len(status.Tasks) > 100 || len(status.Logs) > 100 || len(status.Logs) == 0 || status.Tasks[0].ID != 150 || status.Tasks[0].Payload.Message != "notice" {
		test.Fatal("history not bounded or newest-first")
	}
	if service.local.Respond(150, "accept") == nil || service.local.Respond(1, "reject") != nil || service.local.Respond(1, "accept") == nil {
		test.Fatal("lost pending request or allowed invalid transition")
	}
	if service.local.Status().Tasks[0].Status != "rejected" {
		test.Fatal("rejection not published")
	}
	service.resetLocal()
	if len(service.local.Status().Tasks) != 0 || len(service.drainLocal()) != 0 {
		test.Fatal("old server history survived reset")
	}
}

func TestLocalNoSecrets(test *testing.T) {
	service := &Service{config: Config{TerminalID: 77, ServerURL: "https://user:password@fleet.example/?key=secret", TerminalToken: "private-token", EnrollmentToken: "private-enroll", Name: "device"}}
	service.lastError = "error private-token private-enroll"
	service.publishStatus(true)
	service.recordResult(Task{ID: 2, Type: "reboot"}, FailureProgress("reboot", "POWER_FAILED", "private-token"))
	service.localTask(Task{ID: 3, Type: "assist", PayloadJSON: `{"message":"private-enroll"}`})
	snapshot := service.local.Status()
	data, err := json.Marshal(snapshot)
	if err != nil || !snapshot.Terminal.Online || snapshot.Terminal.ID != 77 || snapshot.Terminal.LastSeen.IsZero() {
		test.Fatal("missing terminal state")
	}
	for _, forbidden := range []string{"private-token", "private-enroll", "password", "secret"} {
		if strings.Contains(string(data), forbidden) {
			test.Fatal("exposed credential")
		}
	}
}

func TestLocalRejectsInvalidTasks(test *testing.T) {
	service := &Service{}
	for _, task := range []Task{
		{ID: 1, Type: "assist", PayloadJSON: `{"command":"run"}`},
		{ID: 2, Type: "notify", PayloadJSON: `{}`},
		{ID: 3, Type: "assist", PayloadJSON: `null`},
		{ID: 4, Type: "assist", PayloadJSON: `{} {}`},
		{ID: 5, Type: "shell", PayloadJSON: `{}`},
	} {
		if result, immediate := service.localTask(task); !immediate || result.Status != "failed" {
			test.Fatal("unsafe local task accepted")
		}
	}
}
