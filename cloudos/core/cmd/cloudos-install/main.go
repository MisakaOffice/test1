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

	"clouddesktop/cloudos/core/internal/disklayout"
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
		return errors.New("expected check-source, preview, fixture, inspect or install")
	}
	verb := arguments[0]
	flags := flag.NewFlagSet(verb, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var execute func() (any, error)
	switch verb {
	case "check-source":
		root := flags.String("source-root", "", "CloudOS root filesystem tree to verify without accessing target devices")
		execute = func() (any, error) {
			if *root == "" {
				return nil, errors.New("check-source requires --source-root")
			}
			version, err := disklayout.CheckInstallSource(ctx, *root)
			return map[string]string{"kernelVersion": version}, err
		}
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
		flags.Uint64Var(&request.ReserveTailGiB, "reserve-tail-gib", 0, "leave this many GiB unallocated after WINCACHE")
		flags.BoolVar(&request.EraseExisting, "erase-existing", false, "explicitly erase all data on the selected offline GPT disk")
		flags.BoolVar(&request.RegisterUEFI, "register-uefi", false, "require UEFI readiness and set the installed CloudOS entry first")
		if verb == "inspect" {
			execute = func() (any, error) { return disklayout.PreviewInstall(ctx, request) }
		} else {
			flags.BoolVar(&request.Apply, "apply", false, "enable writes to the explicitly confirmed disk")
			flags.StringVar(&request.Confirmation, "confirm", "", "exact confirmation value from a separate inspect")
			execute = func() (any, error) { return disklayout.InstallSelectedDisk(ctx, request) }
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
