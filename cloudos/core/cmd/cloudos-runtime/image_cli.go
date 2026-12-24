package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"

	cloudosruntime "clouddesktop/cloudos/core/internal/runtime"
	"clouddesktop/cloudos/core/internal/vhdx"
)

func inspectQCOW2(args []string) (any, error) {
	if len(args) != 1 || args[0] == "" {
		return nil, errors.New("inspect-qcow2 requires exactly one image path")
	}
	path := args[0]
	info, err := cloudosruntime.InspectQCOW2(context.Background(), path)
	if err != nil {
		return nil, err
	}
	return map[string]any{"path": path, "info": info}, nil
}

func convertQCOW2ToVHDX(args []string) (any, error) {
	fs := flag.NewFlagSet("convert-qcow2-to-vhdx", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	input := fs.String("input", "", "source qcow2 path")
	output := fs.String("output", "", "destination VHDX path")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	if *input == "" || *output == "" || fs.NArg() != 0 {
		return nil, errors.New("convert-qcow2-to-vhdx requires --input and --output")
	}
	if _, err := inspectQCOW2([]string{*input}); err != nil {
		return nil, err
	}
	result, err := cloudosruntime.ConvertQCOW2ToVHDX(context.Background(), *input, *output)
	if err != nil {
		return nil, err
	}
	return result, nil
}

func createChild(args []string) (any, error) {
	fs := flag.NewFlagSet("create-child", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	parent := fs.String("parent", "", "parent VHDX path")
	child := fs.String("child", "", "child VHDX path")
	force := fs.Bool("force", false, "replace an existing child atomically")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	if *parent == "" || *child == "" || fs.NArg() != 0 {
		return nil, errors.New("create-child requires --parent and --child")
	}
	info, err := vhdx.CreateDifferencing(*parent, *child, vhdx.DiffOptions{Overwrite: *force})
	if err != nil {
		return nil, err
	}
	return info, nil
}

func verifyChild(args []string) (any, error) {
	parent, child, err := childPaths("verify-child", args)
	if err != nil {
		return nil, err
	}
	if err := vhdx.VerifyChild(parent, child); err != nil {
		return nil, err
	}
	return map[string]any{"parent": parent, "child": child}, nil
}

func restoreChild(args []string) (any, error) {
	fs := flag.NewFlagSet("restore-child", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	parent := fs.String("parent", "", "parent VHDX path")
	child := fs.String("child", "", "current child VHDX path")
	empty := fs.String("empty-child", "", "verified empty child VHDX path")
	recovery := fs.String("recovery-dir", "", "directory for the previous child")
	bootState := fs.String("boot-state", "", "boot-state.json path")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	if *parent == "" || *child == "" || *empty == "" || *recovery == "" || *bootState == "" || fs.NArg() != 0 {
		return nil, errors.New("restore-child requires --parent, --child, --empty-child, --recovery-dir, and --boot-state")
	}
	if err := cloudosruntime.RestoreVHDXChild(context.Background(), cloudosruntime.RestoreChildRequest{
		BasePath:       *parent,
		ChildPath:      *child,
		ChildEmptyPath: *empty,
		RecoveryDir:    *recovery,
		BootStatePath:  *bootState,
	}); err != nil {
		return nil, err
	}
	return map[string]any{"parent": *parent, "child": *child, "restored": true}, nil
}

func childPaths(command string, args []string) (string, string, error) {
	fs := flag.NewFlagSet(command, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	parent := fs.String("parent", "", "parent VHDX path")
	child := fs.String("child", "", "child VHDX path")
	if err := fs.Parse(args); err != nil {
		return "", "", err
	}
	if *parent == "" || *child == "" || fs.NArg() != 0 {
		return "", "", fmt.Errorf("%s requires --parent and --child", command)
	}
	return *parent, *child, nil
}
