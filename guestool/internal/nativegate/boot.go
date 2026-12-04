package nativegate

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"clouddesktop/guestool/internal/vhdhandoff"
)

const WindowsLoader = `\EFI\Microsoft\Boot\bootmgfw.efi`

var (
	bootNumber = regexp.MustCompile(`^[0-9A-Fa-f]{4}$`)
	bootLine   = regexp.MustCompile(`(?i)^Boot([0-9a-f]{4})(\*)?[\t ]+[^\r\n]*?[\t ]+HD\(([0-9]+),GPT,([0-9a-f-]{36}),0x[0-9a-f]+,0x[0-9a-f]+\)/File\((\\EFI\\[^()\r\n]+)\)`)
)

type Runner func(context.Context, ...string) (string, error)

func Check(ctx context.Context, esp, cloud, windows string, run Runner) error {
	return check(ctx, esp, cloud, windows, "", run)
}

func Schedule(ctx context.Context, esp, cloud, windows string, run Runner) (bool, error) {
	if err := Check(ctx, esp, cloud, windows, run); err != nil {
		return false, err
	}
	if _, err := run(ctx, "-n", strings.ToUpper(windows)); err != nil {
		return false, fmt.Errorf("setting one-time BootNext: %w", err)
	}
	if err := check(ctx, esp, cloud, windows, strings.ToUpper(windows), run); err != nil {
		return false, fmt.Errorf("BootNext was requested but not verified; check firmware before restarting: %w", err)
	}
	return true, nil
}

func check(ctx context.Context, esp, cloud, windows, expectedNext string, run Runner) error {
	if !vhdhandoff.ValidUUID(esp) || !bootNumber.MatchString(cloud) || !bootNumber.MatchString(windows) || strings.EqualFold(cloud, windows) || run == nil {
		return errors.New("invalid fixed firmware entries")
	}
	cloud, windows = strings.ToUpper(cloud), strings.ToUpper(windows)
	listing, err := run(ctx, "-v")
	if err != nil {
		return fmt.Errorf("read UEFI entries: %w", err)
	}
	if len(listing) > 1<<20 {
		return errors.New("oversized firmware entry list")
	}
	meta := make(map[string][]string)
	entries := make(map[string][]string)
	for _, raw := range strings.Split(listing, "\n") {
		line := strings.TrimSuffix(raw, "\r")
		if name, value, ok := strings.Cut(line, ":"); ok && (name == "BootOrder" || name == "BootCurrent" || name == "BootNext") {
			meta[name] = append(meta[name], strings.ToUpper(strings.TrimSpace(value)))
		}
		if len(line) >= 9 && strings.HasPrefix(line, "Boot") && bootNumber.MatchString(line[4:8]) {
			key := strings.ToUpper(line[4:8])
			entries[key] = append(entries[key], line)
		}
	}
	if len(meta["BootCurrent"]) != 1 || meta["BootCurrent"][0] != cloud || len(meta["BootOrder"]) != 1 || strings.Split(meta["BootOrder"][0], ",")[0] != cloud {
		return errors.New("CloudOS must be current and first in BootOrder")
	}
	seen := map[string]bool{}
	for _, number := range strings.Split(meta["BootOrder"][0], ",") {
		if !bootNumber.MatchString(number) || seen[number] {
			return errors.New("malformed or ambiguous firmware BootOrder")
		}
		seen[number] = true
	}
	next := meta["BootNext"]
	if expectedNext == "" && len(next) != 0 || expectedNext != "" && (len(next) != 1 || next[0] != expectedNext) {
		return errors.New("existing, missing, or conflicting firmware BootNext")
	}
	for _, number := range []string{cloud, windows} {
		if len(entries[number]) != 1 {
			return fmt.Errorf("missing or ambiguous firmware entry %s", number)
		}
		match := bootLine.FindStringSubmatch(entries[number][0])
		if len(match) == 0 || match[2] != "*" || match[3] != "1" || !strings.EqualFold(match[4], esp) {
			return fmt.Errorf("entry %s does not target the registered ESP", number)
		}
		if trailing := strings.TrimSpace(strings.TrimPrefix(entries[number][0], match[0])); strings.HasPrefix(trailing, "/") || strings.Contains(strings.ToLower(trailing), "hd(") || strings.Contains(strings.ToLower(trailing), "file(") {
			return errors.New("ambiguous firmware device path")
		}
		loader := strings.ToLower(match[5])
		if number == windows && loader != strings.ToLower(WindowsLoader) || number == cloud &&
			loader != `\efi\cloudos\shimx64.efi` && loader != `\efi\cloudos\grubx64.efi` &&
			loader != `\efi\debian\shimx64.efi` && loader != `\efi\debian\grubx64.efi` {
			return fmt.Errorf("unexpected loader path for entry %s", number)
		}
	}
	return nil
}
