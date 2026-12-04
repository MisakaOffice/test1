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

	"clouddesktop/guestool/internal/disklayout"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "cloudos-install:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, arguments []string, stdout io.Writer) error {
	if len(arguments) == 0 {
		return errors.New("expected preview, fixture, inspect or install")
	}
	verb := arguments[0]
	flags := flag.NewFlagSet(verb, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var execute func() (any, error)
	switch verb {
	case "preview":
		total := flags.Uint64("total-bytes", 0, "disk size in bytes")
		cloud := flags.Uint64("cloud-gib", 12, "CloudOS partition size in GiB")
		sector := flags.Uint64("sector-size", 512, "logical sector size in bytes")
		execute = func() (any, error) { return disklayout.PreviewWithSectorSize(*total, *cloud, *sector) }
	case "fixture":
		output := flags.String("output", "", "absent .img file path in a trusted directory")
		sector := flags.Uint64("sector-size", 512, "logical sector size in bytes")
		execute = func() (any, error) {
			plan, err := disklayout.PreviewWithSectorSize(128_000_000_000, 12, *sector)
			if err != nil {
				return nil, err
			}
			identity, err := disklayout.WriteFixtureImage(ctx, *output, *sector)
			return struct {
				Identity           disklayout.Identity `json:"identity"`
				Plan               disklayout.Plan     `json:"plan"`
				LogicalSectorBytes uint64              `json:"logicalSectorBytes"`
			}{Identity: identity, Plan: plan, LogicalSectorBytes: *sector}, err
		}
	case "inspect", "install":
		var request disklayout.InstallRequest
		flags.StringVar(&request.TargetDisk, "target", "", "canonical path of an explicitly selected local whole disk")
		flags.StringVar(&request.SourceRoot, "source-root", "", "exact read-only mount of a complete CloudOS root filesystem")
		flags.Uint64Var(&request.CloudGiB, "cloud-gib", 12, "CloudOS partition size in GiB")
		if verb == "inspect" {
			execute = func() (any, error) { return disklayout.PreviewInstall(ctx, request) }
		} else {
			flags.BoolVar(&request.Apply, "apply", false, "enable writes to the confirmed empty disk")
			flags.StringVar(&request.Confirmation, "confirm", "", "exact confirmation value from a separate inspect")
			execute = func() (any, error) {
				identity, err := disklayout.InstallEmptyDisk(ctx, request)
				return struct {
					Identity         disklayout.Identity `json:"identity"`
					Layout           string              `json:"layout"`
					CloudLoader      string              `json:"cloudLoader"`
					BootRegistration string              `json:"bootRegistration"`
				}{Identity: identity, Layout: "installed", CloudLoader: disklayout.BootLoaderPath, BootRegistration: "unconfigured"}, err
			}
		}
	default:
		return fmt.Errorf("unknown command %q", verb)
	}
	if err := flags.Parse(arguments[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	result, err := execute()
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(stdout)
	encoder.SetIndent("", "  ")
	return encoder.Encode(result)
}
