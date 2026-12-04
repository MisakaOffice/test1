package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"time"
)

func runWaitX() (any, error) {
	if os.Geteuid() <= 0 {
		return nil, errors.New("wait-x requires an unprivileged Unix user")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	err := waitForX(ctx, time.Second, func(probeCtx context.Context) error {
		command := exec.CommandContext(probeCtx, "/usr/bin/xset", "q")
		command.Env = []string{"DISPLAY=:1", "XAUTHORITY=/home/tci/.Xauthority", "LC_ALL=C"}
		return command.Run()
	})
	if err != nil {
		return nil, fmt.Errorf("X11 display :1 not ready for the kiosk user: %w", err)
	}
	return map[string]bool{"ready": true}, nil
}

func waitForX(ctx context.Context, interval time.Duration, probe func(context.Context) error) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		err := probe(probeCtx)
		cancel()
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(interval):
		}
	}
}
