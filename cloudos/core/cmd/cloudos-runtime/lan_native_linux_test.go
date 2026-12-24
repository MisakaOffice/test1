//go:build linux

package main

import (
	"errors"
	"testing"

	"clouddesktop/cloudos/core/internal/factorynative"
)

func TestLANLocalStateRequiresAValidRegisteredSystem(t *testing.T) {
	for _, system := range []string{"", "../other", "win10-ltsc"} {
		state := factorynative.DistributionState{SystemID: system}
		got, err := validateLANLocalState(state, nil)
		if system == "win10-ltsc" {
			if err != nil || got.SystemID != system {
				t.Fatalf("rejected registered system %q: %v", system, err)
			}
		} else if err == nil {
			t.Fatalf("accepted invalid system %q", system)
		}
	}
	failure := errors.New("unverified layout")
	if _, err := validateLANLocalState(factorynative.DistributionState{}, failure); !errors.Is(err, failure) {
		t.Fatalf("lost backend failure: %v", err)
	}
}
