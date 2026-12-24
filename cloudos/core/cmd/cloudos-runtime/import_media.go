package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"regexp"
	"strings"
	"unicode"

	cloudosruntime "clouddesktop/cloudos/core/internal/runtime"
)

var errMediaArguments = errors.New("invalid removable media arguments")
var mediaIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

func handleImportMedia(ctx context.Context, command string, args []string) (any, error) {
	if command == "list-import-media" {
		if len(args) != 0 {
			return nil, errMediaArguments
		}
		devices, err := cloudosruntime.ListImportMedia(ctx)
		if err != nil {
			return nil, err
		}
		if devices == nil {
			devices = []cloudosruntime.ImportMediaDevice{}
		}
		return map[string]any{"devices": devices}, nil
	}
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	deviceID := flags.String("device-id", "", "removable volume identifier")
	var relativePath string
	switch command {
	case "browse-import-media":
		flags.StringVar(&relativePath, "directory", "", "directory relative to the volume root")
	case "import-media-image":
		flags.StringVar(&relativePath, "relative-path", "", "image relative to the volume root")
	default:
		return nil, errMediaArguments
	}
	if err := flags.Parse(args); err != nil {
		return nil, fmt.Errorf("%w: %v", errMediaArguments, err)
	}
	if flags.NArg() != 0 || !mediaIDPattern.MatchString(*deviceID) {
		return nil, errMediaArguments
	}
	if relativePath != "" && (!fs.ValidPath(relativePath) || relativePath == "." || strings.ContainsAny(relativePath, `\:`) || strings.IndexFunc(relativePath, unicode.IsControl) >= 0) {
		return nil, errMediaArguments
	}
	if command == "browse-import-media" {
		return cloudosruntime.BrowseImportMedia(ctx, *deviceID, relativePath)
	}
	if relativePath == "" {
		return nil, errMediaArguments
	}
	return importToRegisteredStore(ctx, *deviceID, relativePath)
}
