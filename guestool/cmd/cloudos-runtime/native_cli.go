package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"regexp"
	"strings"

	"clouddesktop/guestool/internal/disklayout"
)

var errNativeArguments = errors.New("invalid native desktop arguments")
var nativeID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
var dosDevice = regexp.MustCompile(`(?i)^(CON|PRN|AUX|NUL|COM[0-9]|LPT[0-9])(\.|$)`)

func validNativeID(value string) bool {
	return nativeID.MatchString(value) && !strings.HasSuffix(value, ".") && !dosDevice.MatchString(value)
}

func requiresNativeMaintenance(command, role string) bool {
	switch command {
	case "native-layout", "native-status", "native-data-create":
		return false
	case "native-start":
		return role != "guest" && role != "user"
	default:
		return true
	}
}

type nativeRequest struct {
	SystemID, Version, Role, Name string
	SizeGB                        uint64
}
type nativeReply struct {
	Status    string   `json:"status"`
	Reason    string   `json:"reason,omitempty"`
	Ready     bool     `json:"ready"`
	BootNext  bool     `json:"boot_next"`
	DataState string   `json:"data_state"`
	DataSize  uint64   `json:"data_size_gib,omitempty"`
	SystemID  string   `json:"system_id,omitempty"`
	Version   string   `json:"version,omitempty"`
	Role      string   `json:"role,omitempty"`
	Versions  []string `json:"versions,omitempty"`
	BaseKey   string   `json:"base_key,omitempty"`
}

func handleNative(ctx context.Context, command string, args []string) (any, error) {
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var req nativeRequest
	switch command {
	case "native-layout":
		flags.Uint64Var(&req.SizeGB, "disk-gb", 128, "nominal disk size in GB")
	case "native-data-create":
		flags.Uint64Var(&req.SizeGB, "size-gib", 0, "requested personal capacity in GiB")
	default:
		flags.StringVar(&req.SystemID, "system-id", "", "registered desktop ID")
		flags.StringVar(&req.Version, "version", "", "published version")
		flags.StringVar(&req.Role, "role", "guest", "guest, user, admin")
		if command == "native-snapshot" || command == "native-publish" {
			flags.StringVar(&req.Name, "name", "", "new name")
		}
	}
	if err := flags.Parse(args); err != nil {
		return nil, fmt.Errorf("%w: %s", errNativeArguments, err)
	}
	if flags.NArg() != 0 {
		return nil, errNativeArguments
	}
	if command == "native-layout" {
		cloud := map[uint64]uint64{128: 12, 256: 48, 512: 96, 1024: 192}[req.SizeGB]
		if cloud == 0 {
			return nil, errNativeArguments
		}
		plan, err := disklayout.Preview(req.SizeGB*1000000000, cloud)
		if err != nil {
			return nil, err
		}
		parts := make([]map[string]any, 0, 4)
		for _, part := range plan.Partitions {
			fs := part.Filesystem
			if fs == "vfat" {
				fs = "FAT32"
			} else if fs == "ntfs" {
				fs = "NTFS"
			}
			parts = append(parts, map[string]any{"number": part.Number, "role": strings.ToUpper(part.Role), "filesystem": fs, "size_bytes": part.SizeBytes})
		}
		return map[string]any{"capacity_bytes": plan.TotalBytes, "partitions": parts, "system_reserve_bytes": plan.CacheSystemReserveBytes, "shared_bytes": plan.CacheSharedBytes}, nil
	}
	if command == "native-data-create" {
		if req.SizeGB < 1 || req.SizeGB > 1024 {
			return nil, errNativeArguments
		}
	} else if !validNativeID(req.SystemID) || req.Version != "" && !validNativeID(req.Version) || req.Role != "guest" && req.Role != "user" && req.Role != "admin" {
		return nil, errNativeArguments
	}
	if (command == "native-snapshot" || command == "native-publish") && (req.Role != "admin" || req.Version == "" || !validNativeID(req.Name)) {
		return nil, errNativeArguments
	}
	return nativeInstalled(ctx, command, req)
}
