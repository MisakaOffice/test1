package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"clouddesktop/cloudos/core/internal/oscapture"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout, os.Stderr, oscapture.List, oscapture.Export); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, output, diagnostics io.Writer,
	list func(context.Context) (oscapture.Inventory, error), export func(context.Context, oscapture.Request) (oscapture.Result, error)) error {
	usage := errors.New("usage: cloudos-capture list | cloudos-capture export --source-id ID --target-id ID --name NAME")
	if len(args) == 0 {
		return usage
	}
	encoder := json.NewEncoder(output)
	switch args[0] {
	case "list":
		if len(args) != 1 {
			return usage
		}
		inventory, err := list(ctx)
		if err != nil {
			return err
		}
		return encoder.Encode(inventory)
	case "export":
		var request oscapture.Request
		flags := flag.NewFlagSet("export", flag.ContinueOnError)
		flags.SetOutput(io.Discard)
		flags.StringVar(&request.SourceID, "source-id", "", "listed system identity")
		flags.StringVar(&request.TargetID, "target-id", "", "listed destination identity")
		flags.StringVar(&request.Name, "name", "", "bundle file name")
		if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 || request.SourceID == "" || request.TargetID == "" || request.Name == "" {
			return usage
		}
		progress := json.NewEncoder(diagnostics)
		var lastPhase string
		var lastTime time.Time
		request.Progress = func(event oscapture.Progress) {
			if event.Phase != lastPhase || event.Done == event.Total || time.Since(lastTime) >= time.Second {
				_ = progress.Encode(event)
				lastPhase, lastTime = event.Phase, time.Now()
			}
		}
		result, err := export(ctx, request)
		if err != nil {
			return err
		}
		return encoder.Encode(result)
	default:
		return usage
	}
}
