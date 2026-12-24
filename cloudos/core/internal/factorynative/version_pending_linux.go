package factorynative

import (
	"context"
	"fmt"
	"strings"
)

func checkVersionWindowsPending(ctx context.Context, device string) error {
	files, err := runTool(ctx, "/usr/bin/ntfsls", 8*mib, "--all", "--system", "--path", "/Windows/WinSxS", device)
	if err != nil {
		return fmt.Errorf("cannot verify Windows servicing markers: %w", err)
	}
	for _, name := range strings.Split(string(files), "\n") {
		if strings.EqualFold(name, "pending.xml") || strings.EqualFold(name, "reboot.xml") {
			return fmt.Errorf("Windows servicing file %s is present; resume the draft and complete the update", name)
		}
	}
	return checkVersionPendingHives(func(name string, limit int) (bcdHive, error) {
		data, err := runTool(ctx, "/usr/bin/ntfscat", limit, device, "/Windows/System32/config/"+name)
		if err != nil {
			return bcdHive{}, fmt.Errorf("cannot read bounded Windows %s hive: %w", name, err)
		}
		hive, err := openVersionWindowsHive(data)
		if err != nil {
			return bcdHive{}, fmt.Errorf("cannot establish clean Windows %s hive: %w", name, err)
		}
		return hive, nil
	})
}
