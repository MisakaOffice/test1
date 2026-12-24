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

const usage = "usage: cloudos-expand preview --target /dev/DEVICE --target-root /mnt/offline [--add-gib N | --use-all]"
const rawUsage = "usage: cloudos-expand rehearse --source /path/source.raw --workspace /path/new-directory [--sector-size 512|4096] [--add-gib N | --use-all]"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "cloudos-expand:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, arguments []string, stdout io.Writer) error {
	if len(arguments) == 0 {
		return errors.New(usage)
	}
	switch arguments[0] {
	case "help", "-h", "--help":
		_, err := fmt.Fprintln(stdout, usage+"\n"+rawUsage)
		return err
	case "apply", "recover":
		return errors.New("expansion writes and automatic recovery are disabled")
	case "rehearse":
		return runRaw(ctx, arguments[1:], stdout)
	case "preview":
	default:
		return fmt.Errorf("unknown command %q; %s", arguments[0], usage)
	}
	flags := flag.NewFlagSet("preview", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var request disklayout.ExpandRequest
	flags.StringVar(&request.TargetDisk, "target", "", "canonical whole disk under /dev")
	flags.StringVar(&request.TargetRoot, "target-root", "", "read-only mount of the offline P3 root")
	flags.Uint64Var(&request.AddGiB, "add-gib", 0, "amount to add in GiB")
	flags.BoolVar(&request.UseAll, "use-all", false, "use all contiguous space after P4")
	if err := flags.Parse(arguments[1:]); errors.Is(err, flag.ErrHelp) {
		_, err = fmt.Fprintln(stdout, usage)
		return err
	} else if err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	preview, err := disklayout.PreviewExpansion(ctx, request)
	if err != nil {
		return err
	}
	return writeJSON(stdout, preview)
}

func runRaw(ctx context.Context, arguments []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("rehearse", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var request disklayout.RawExpandRequest
	flags.StringVar(&request.Source, "source", "", "absolute path of the original raw image, opened read-only")
	flags.StringVar(&request.Workspace, "workspace", "", "absolute path of an absent private rehearsal directory")
	flags.Uint64Var(&request.SectorBytes, "sector-size", 512, "logical sector size")
	flags.Uint64Var(&request.AddGiB, "add-gib", 0, "amount to add in GiB")
	flags.BoolVar(&request.UseAll, "use-all", false, "use all contiguous space after P4")
	if err := flags.Parse(arguments); errors.Is(err, flag.ErrHelp) {
		_, err = fmt.Fprintln(stdout, rawUsage)
		return err
	} else if err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	result, err := disklayout.RehearseRawExpansion(ctx, request)
	if err != nil {
		return err
	}
	return writeJSON(stdout, result)
}

func writeJSON(stdout io.Writer, result any) error {
	encoder := json.NewEncoder(stdout)
	encoder.SetIndent("", "  ")
	return encoder.Encode(result)
}
