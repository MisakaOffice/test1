package agent

import (
	"context"
	"fmt"
	"log"
	"sync"
	"time"
)

type SimulatorConfig struct {
	ServerURL string
	Count     int
	Interval  time.Duration
}

func RunSimulator(ctx context.Context, cfg SimulatorConfig) error {
	if cfg.Count <= 0 {
		cfg.Count = 1
	}
	if cfg.Interval <= 0 {
		cfg.Interval = 5 * time.Second
	}

	var wg sync.WaitGroup
	for i := 1; i <= cfg.Count; i++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			runOne(ctx, cfg, index)
		}(i)
	}
	wg.Wait()
	return nil
}

func runOne(ctx context.Context, cfg SimulatorConfig, index int) {
	client := NewClient(cfg.ServerURL)
	mac := fmt.Sprintf("02:00:00:00:%02x:%02x", index/255, index%255)
	name := fmt.Sprintf("sim-pc-%02d", index)
	reg, err := client.Register(RegisterRequest{
		Name:      name,
		MAC:       mac,
		IP:        fmt.Sprintf("192.168.1.%d", 20+index),
		Hostname:  name,
		BootMode:  "UEFI",
		AgentMode: "guest",
		CPU:       "Simulated CPU",
		Memory:    8 * 1024 * 1024 * 1024,
		DiskSize:  256 * 1024 * 1024 * 1024,
	})
	if err != nil {
		log.Printf("[%s] register failed: %v", name, err)
		return
	}
	log.Printf("[%s] registered terminal_id=%d", name, reg.TerminalID)

	ticker := time.NewTicker(cfg.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := client.Heartbeat(HeartbeatRequest{Status: "online_guest", IP: fmt.Sprintf("192.168.1.%d", 20+index), CurrentSystem: "simulated"}); err != nil {
				log.Printf("[%s] heartbeat failed: %v", name, err)
				continue
			}
			tasks, err := client.Tasks()
			if err != nil {
				log.Printf("[%s] task poll failed: %v", name, err)
				continue
			}
			for _, task := range tasks {
				executeTask(ctx, client, name, task)
			}
		}
	}
}

func executeTask(ctx context.Context, client *Client, name string, task Task) {
	for _, stage := range StagesForTask(task) {
		select {
		case <-ctx.Done():
			return
		case <-time.After(700 * time.Millisecond):
		}
		status := stage.Status
		if status == "" {
			status = "running"
		}
		err := client.ReportProgress(task.ID, TaskProgressRequest{
			Status:   status,
			Progress: stage.Progress,
			Stage:    stage.Stage,
			Message:  fmt.Sprintf("%s %s", task.Type, stage.Stage),
		})
		if err != nil {
			log.Printf("[%s] report task %d failed: %v", name, task.ID, err)
			return
		}
	}
	log.Printf("[%s] task %d completed", name, task.ID)
}
