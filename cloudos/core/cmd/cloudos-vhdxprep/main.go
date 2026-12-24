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
	"strings"

	"clouddesktop/cloudos/core/internal/vhdxprep"
)

func parseArgs(args []string, stderr io.Writer) (vhdxprep.Config, error) {
	flags := flag.NewFlagSet("cloudos-vhdxprep", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var config vhdxprep.Config
	flags.Usage = func() {
		fmt.Fprintln(stderr, "Usage: cloudos-vhdxprep [register|approve-offline|export|protect-factory-cache] [flags]")
		fmt.Fprintln(stderr, "Runs only in supported x64 UEFI WinPE; dry-run unless --apply and --confirm-disk are both supplied.")
		flags.PrintDefaults()
	}
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		config.Operation, args = vhdxprep.Operation(args[0]), args[1:]
		switch config.Operation {
		case vhdxprep.Register, vhdxprep.ApproveOffline, vhdxprep.Export, vhdxprep.ProtectFactory:
		default:
			return config, errors.New("expected register, approve-offline, export or protect-factory-cache")
		}
	}
	flags.StringVar(&config.DiskGUID, "disk-guid", "", "target physical GPT disk GUID")
	flags.StringVar(&config.ESPPartUUID, "esp-partuuid", "", "target GPT P1 ESP partition GUID")
	flags.StringVar(&config.CachePartUUID, "cache-partuuid", "", "target GPT P4 WINCACHE partition GUID")
	flags.StringVar(&config.WindowsPartUUID, "windows-partuuid", "", "GPT partition GUID inside the attached child")
	flags.StringVar(&config.ESP, "esp", "", "direct ESP volume letter, e.g. S:")
	flags.StringVar(&config.Cache, "cache", "", "direct P4 volume letter, e.g. P:")
	flags.StringVar(&config.Windows, "windows", "", "direct letter for the read-only attached Windows volume, e.g. W:")
	flags.StringVar(&config.BaseVersion, "base-version", "", "64-character lowercase BaseKey for the selected deployed version")
	flags.BoolVar(&config.Apply, "apply", false, "permit the selected operation to write to the confirmed deployment")
	flags.StringVar(&config.ConfirmDisk, "confirm-disk", "", "repeat the exact target physical GPT disk GUID for apply")
	flags.StringVar(&config.SystemID, "system-id", "", "export: CloudOS source system ID")
	flags.StringVar(&config.SourceVersion, "version", "", "export: source version used to derive BaseKey")
	flags.StringVar(&config.ExportRole, "role", "", "export: admin (Linux must independently validate the role)")
	flags.StringVar(&config.ExportName, "name", "", "export: new export directory component")
	flags.Uint64Var(&config.ExportReserveBytes, "reserve-bytes", 0, "export: bytes reserved for system growth and all other commitments, at least 16 GiB")
	flags.StringVar(&config.FactoryProfile, "factory-profile", "", "protect-factory-cache: trusted v5 registration copy on WinPE source media")
	flags.StringVar(&config.ProfileSHA256, "profile-sha256", "", "protect-factory-cache: independently trusted SHA-256 of the registration copy")
	flags.StringVar(&config.BackupDir, "backup-dir", "", "protect-factory-cache: existing backup directory on WinPE source media")
	if err := flags.Parse(args); err != nil {
		return config, err
	}
	if flags.NArg() != 0 {
		return config, errors.New("unexpected positional arguments")
	}
	return config, nil
}

func main() {
	config, err := parseArgs(os.Args[1:], os.Stderr)
	if errors.Is(err, flag.ErrHelp) {
		return
	}
	if err == nil {
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
		result, runErr := vhdxprep.Run(ctx, config)
		cancel()
		err = runErr
		if err == nil {
			err = json.NewEncoder(os.Stdout).Encode(result)
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
