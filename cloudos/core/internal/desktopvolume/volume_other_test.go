//go:build !linux

package desktopvolume

import (
	"errors"
	"testing"
)

func TestNonLinuxVolumeRefusesOperations(t *testing.T) {
	volume := Volume{Profile: enrolled}
	ctx := t.Context()
	for _, err := range []error{volume.Check(ctx), volume.CheckOffline(ctx), volume.Capture(ctx, nil, nil), volume.Restore(ctx, nil, ""), volume.Schedule(ctx)} {
		if !errors.Is(err, errLinuxOnly) {
			t.Fatalf("expected an unsupported platform error: %v", err)
		}
	}
}
