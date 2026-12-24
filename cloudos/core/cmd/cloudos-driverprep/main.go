package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"clouddesktop/cloudos/core/internal/winpackage"
	"clouddesktop/cloudos/core/internal/winprovision"
)

type response struct {
	OK     bool   `json:"ok"`
	Result any    `json:"result,omitempty"`
	Error  string `json:"error,omitempty"`
}

func run(args []string, output io.Writer) int {
	emit := func(code int, result any, err error) int {
		reply := response{OK: code == 0, Result: result}
		if err != nil {
			reply.Error = err.Error()
		}
		if err := json.NewEncoder(output).Encode(reply); err != nil {
			return 1
		}
		return code
	}
	if len(args) == 1 && (args[0] == "help" || args[0] == "--help") {
		return emit(0, []string{"inspect --package-dir <absolute-directory>", `service --package-dir <absolute-directory> --windows-root W:\ --handoff-esp <GPT GUID> [--apply --confirm-windows-root W:\]`}, nil)
	}
	if len(args) == 0 || args[0] != "inspect" && args[0] != "service" {
		return emit(2, nil, fmt.Errorf("expected inspect or service; see help"))
	}
	var req winprovision.Request
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&req.Package, "package-dir", "", "fixed driver package directory")
	if args[0] == "service" {
		flags.StringVar(&req.Root, "windows-root", "", "mounted offline Windows volume root")
		flags.StringVar(&req.ESP, "handoff-esp", "", "dedicated ESP partition GUID")
		flags.BoolVar(&req.Apply, "apply", false, "service the offline test Windows installation")
		flags.StringVar(&req.ConfirmRoot, "confirm-windows-root", "", "must exactly match the offline volume root")
	}
	if err := flags.Parse(args[1:]); err != nil {
		return emit(2, nil, err)
	}
	if flags.NArg() != 0 || !filepath.IsAbs(req.Package) || filepath.Clean(req.Package) != req.Package {
		return emit(2, nil, fmt.Errorf("expected one canonical absolute package directory and no positional arguments"))
	}
	if args[0] == "service" {
		result, err := winprovision.Service(context.Background(), req)
		if err != nil {
			return emit(1, result, err)
		}
		return emit(0, result, nil)
	}
	result, err := winpackage.Inspect(context.Background(), req.Package)
	if err != nil {
		return emit(1, result, err)
	}
	if !result.SignatureVerified || !result.StructureValid {
		return emit(1, result, fmt.Errorf("driver package is not qualified: %s", result.Status))
	}
	return emit(0, result, nil)
}

func main() { os.Exit(run(os.Args[1:], os.Stdout)) }
