package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"clouddesktop/cloudos/core/internal/factorynative"
)

func main() {
	var req factorynative.BlankDistributionProvision
	flag.StringVar(&req.SystemID, "system-id", "", "locally approved Windows system ID")
	flag.StringVar(&req.Name, "name", "", "local CloudOS enrollment name")
	flag.StringVar(&req.ConfirmDiskGUID, "confirm-disk-guid", "", "exact GPT GUID of the installed CloudOS disk")
	flag.StringVar(&req.BootManager, "boot-manager", "", "absolute path of the trusted Microsoft x64 EFI boot manager")
	flag.StringVar(&req.BootManagerSHA256, "boot-manager-sha256", "", "independently verified SHA-256 of the boot manager")
	flag.StringVar(&req.BCDTemplate, "bcd-template", "", "absolute path of the trusted offline native VHDX BCD template")
	flag.StringVar(&req.BCDTemplateSHA256, "bcd-template-sha256", "", "independently verified SHA-256 of the BCD template")
	flag.Parse()
	if flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	state, err := factorynative.ProvisionBlankDistribution(ctx, req)
	stop()
	if err == nil {
		err = json.NewEncoder(os.Stdout).Encode(state)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
