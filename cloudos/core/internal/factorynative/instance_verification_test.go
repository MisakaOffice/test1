package factorynative

import (
	"errors"
	"os"
	"testing"

	"clouddesktop/cloudos/core/internal/systemcatalog"
)

func TestWindowsVerificationDoesNotHoldSelectorLockDuringOperation(t *testing.T) {
	locked := false
	registered := profile{systemID: "test-system"}
	open := func(use func(profile, windowsDeploymentCheck) error) error {
		locked = true
		defer func() { locked = false }()
		return use(registered, func(string, systemcatalog.Instance, map[systemcatalog.Role]*os.File) (string, error) {
			return "Boot0007", nil
		})
	}
	err := withReleasedWindowsVerifier(open, func(got profile, verify windowsDeploymentCheck) error {
		if got != registered {
			t.Fatal("registered profile was not preserved")
		}
		if locked {
			t.Fatal("selector lock remained held while the Windows operation ran")
		}
		entry, err := verify("pool", systemcatalog.Instance{}, nil)
		if err != nil || entry != "Boot0007" {
			t.Fatalf("verification failed: entry=%q err=%v", entry, err)
		}
		if locked {
			t.Fatal("selector lock remained held after verification")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestWindowsVerificationRejectsChangedRegistration(t *testing.T) {
	first := true
	open := func(use func(profile, windowsDeploymentCheck) error) error {
		registered := profile{systemID: "first"}
		if !first {
			registered.systemID = "changed"
		}
		first = false
		return use(registered, func(string, systemcatalog.Instance, map[systemcatalog.Role]*os.File) (string, error) {
			return "Boot0007", nil
		})
	}
	err := withReleasedWindowsVerifier(open, func(_ profile, verify windowsDeploymentCheck) error {
		_, err := verify("pool", systemcatalog.Instance{}, nil)
		if !errors.Is(err, systemcatalog.ErrOwnership) {
			t.Fatalf("changed registration was accepted: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
