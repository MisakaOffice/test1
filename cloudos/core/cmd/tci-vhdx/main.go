// Command tci-vhdx inspects VHDX files and creates empty differencing VHDX
// children for CloudOS instant restore.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"

	"clouddesktop/cloudos/core/internal/vhdx"
)

const usage = `usage:
  tci-vhdx inspect <file.vhdx>
  tci-vhdx create-diff --parent <base.vhdx> --out <child.vhdx> [--force] [--block-size-mb N]
                       [--absolute-win32-path PATH] [--new-disk-id]
  tci-vhdx verify-child --parent <base.vhdx> --child <child.vhdx>
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	var err error
	switch args[0] {
	case "inspect":
		err = runInspect(args[1:], stdout)
	case "create-diff":
		err = runCreateDiff(args[1:], stdout)
	case "verify-child":
		err = runVerifyChild(args[1:], stdout)
	case "-h", "--help", "help":
		fmt.Fprint(stdout, usage)
		return 0
	default:
		fmt.Fprintf(stderr, "unknown command %q\n%s", args[0], usage)
		return 2
	}
	if err != nil {
		fmt.Fprintf(stderr, "tci-vhdx: %v\n", err)
		return 1
	}
	return 0
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func runInspect(args []string, stdout io.Writer) error {
	if len(args) != 1 {
		return fmt.Errorf("inspect takes exactly one file")
	}
	info, err := vhdx.Inspect(args[0])
	if err != nil {
		return err
	}
	return writeJSON(stdout, info)
}

func runCreateDiff(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("create-diff", flag.ContinueOnError)
	parent := fs.String("parent", "", "parent VHDX path")
	out := fs.String("out", "", "child VHDX path to create")
	force := fs.Bool("force", false, "atomically replace an existing child")
	blockSizeMB := fs.Uint("block-size-mb", 0, "payload block size in MiB (default 2)")
	absWin32 := fs.String("absolute-win32-path", "", "optional absolute Windows path of the parent to record")
	newDiskID := fs.Bool("new-disk-id", false, "generate a new virtual disk ID instead of inheriting the parent's")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *parent == "" || *out == "" || fs.NArg() != 0 {
		return fmt.Errorf("create-diff requires --parent and --out")
	}
	info, err := vhdx.CreateDifferencing(*parent, *out, vhdx.DiffOptions{
		BlockSize:         uint32(*blockSizeMB) * vhdx.MiB,
		AbsoluteWin32Path: *absWin32,
		Overwrite:         *force,
		NewVirtualDiskID:  *newDiskID,
	})
	if err != nil {
		return err
	}
	return writeJSON(stdout, info)
}

func runVerifyChild(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("verify-child", flag.ContinueOnError)
	parent := fs.String("parent", "", "parent VHDX path")
	child := fs.String("child", "", "child VHDX path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *parent == "" || *child == "" || fs.NArg() != 0 {
		return fmt.Errorf("verify-child requires --parent and --child")
	}
	if err := vhdx.VerifyChild(*parent, *child); err != nil {
		return err
	}
	return writeJSON(stdout, map[string]any{"ok": true, "parent": *parent, "child": *child})
}
