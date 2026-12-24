package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"clouddesktop/cloudos/core/internal/factorynative"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := runFactoryCLI(ctx, os.Args[1:], os.Stdout, os.Stderr, factorynative.Run, factorynative.RunVersion)
	stop()
	os.Exit(code)
}

func runFactoryCLI(ctx context.Context, args []string, stdout, stderr io.Writer,
	run func(context.Context, string) (factorynative.Result, error), runVersion func(context.Context, string) (factorynative.VersionResult, error)) int {
	var verb string
	if len(args) == 1 {
		verb = args[0]
	}
	var result any
	var err error
	switch verb {
	case "protocol":
		result = struct {
			HandoffSchemaVersion int    `json:"handoffSchemaVersion"`
			HandoffVerification  string `json:"handoffVerification"`
		}{2, "sealed-metadata"}
	case "keep-v2", "restore-v2":
		result, err = run(ctx, verb[:len(verb)-len("-v2")])
	default:
		switch {
		case factorynative.ValidVersionVerb(verb):
			result, err = runVersion(ctx, verb)
		case factorynative.ValidVerb(verb):
			result, err = run(ctx, verb)
		default:
			fmt.Fprintln(stderr, "usage: /usr/local/libexec/cloudos-factory-native <protocol|status|keep-v2|restore-v2|keep|restore|seal|baseline-status|baseline-boot-status|baseline-start|baseline-persist|baseline-persist-resume|baseline-persist-publish|baseline-persist-discard|baseline-update|baseline-resume|baseline-publish|baseline-discard|baseline-rollback|baseline-init|baseline-migrate|baseline-migrate-rollback|baseline-recover|baseline-reclaim|baseline-reclaim-orphans|baseline-repair|baseline-compact-base|baseline-compact-base-rollback>")
			return 2
		}
	}
	if err == nil {
		err = json.NewEncoder(stdout).Encode(result)
	}
	if err != nil {
		fmt.Fprintf(stderr, "cloudos-factory-native: %v\n", err)
		return 1
	}
	return 0
}
