package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
)

func runGUI() (any, error) {
	startGUIPrewarm()
	command := exec.CommandContext(context.Background(), "/usr/bin/electron", installedGUIPath)
	command.Stdout = os.Stdout
	command.Stderr = os.Stderr
	if err := command.Run(); err != nil {
		return nil, fmt.Errorf("electron GUI exited: %w", err)
	}
	return map[string]any{"started": true, "program": "/usr/bin/electron"}, nil
}

func startGUIPrewarm() {
	if os.Getenv("CLOUDOS_UI_MODE") != "boot-selector" || os.Geteuid() == 0 {
		return
	}
	command := exec.Command("/usr/bin/sudo", "-n", "/usr/local/libexec/cloudos-runtime", "internal-warm-default")
	command.Stdout = io.Discard
	command.Stderr = io.Discard
	if err := command.Start(); err != nil {
		return
	}
	go func() { _ = command.Wait() }()
}
