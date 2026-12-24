package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"clouddesktop/cloudos/core/internal/factorynative"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: cloudos-fastboot-check INSTANCE_ID")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	report, err := factorynative.InspectFastboot(ctx, os.Args[1])
	stop()
	result := struct {
		factorynative.FastbootCheck
		PreflightPassed bool   `json:"preflightPassed"`
		Reason          string `json:"reason,omitempty"`
	}{FastbootCheck: report, PreflightPassed: err == nil}
	if err != nil {
		result.Reason = err.Error()
	}
	if json.NewEncoder(os.Stdout).Encode(result) != nil || err != nil {
		os.Exit(1)
	}
}
