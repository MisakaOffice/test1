package main

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"clouddesktop/cloudos/core/internal/factorynative"
	"clouddesktop/cloudos/core/internal/imagebundle"
	"clouddesktop/cloudos/core/internal/systemcatalog"
)

func TestPoolRecoveryCapabilityRequiresInstalledPoolSupport(t *testing.T) {
	for _, test := range []struct {
		name                        string
		helper, factory, standalone bool
		want                        bool
	}{
		{"registered", true, true, false, true},
		{"standalone", false, false, true, true},
		{"legacy only", true, false, false, false},
		{"without pool", false, false, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			caps := installedMaintenanceCapabilities(test.helper, test.factory, test.standalone)
			if slices.Contains(caps, "pool-recover") != test.want {
				t.Fatalf("unexpected capabilities: %v", caps)
			}
		})
	}
}

func TestPoolRecoveryDoesNotRequestImportSpaceOrMedia(t *testing.T) {
	id := strings.Repeat("a", 32)
	args := map[string]json.RawMessage{"kind": json.RawMessage(`"delete"`), "instanceId": json.RawMessage(`"` + id + `"`)}
	called := false
	stopped := errors.New("verified mount failed")
	_, err := recoverInstancePool(context.Background(), args, func(_ context.Context, write bool, manifest *imagebundle.Manifest, use func(systemcatalog.Catalog, factorynative.InstancePreparation, string) error) error {
		called = true
		if !write || manifest != nil || use == nil {
			t.Fatalf("recovery must request a verified write mount without import preflight: %t %v", write, manifest)
		}
		return stopped
	})
	if !called || !errors.Is(err, stopped) {
		t.Fatalf("mount guard result lost: called %t, %v", called, err)
	}
	for _, invalid := range []map[string]json.RawMessage{
		{}, {"kind": json.RawMessage(`"delete"`), "instanceId": json.RawMessage(`"/dev/sda"`)},
		{"kind": json.RawMessage(`"write"`), "instanceId": args["instanceId"]},
		{"kind": args["kind"], "instanceId": args["instanceId"], "path": json.RawMessage(`"/dev/sda"`)},
	} {
		if _, err := recoverInstancePool(context.Background(), invalid, func(context.Context, bool, *imagebundle.Manifest, func(systemcatalog.Catalog, factorynative.InstancePreparation, string) error) error {
			t.Fatal("invalid request reached the pool")
			return nil
		}); err == nil {
			t.Fatalf("invalid recovery accepted: %v", invalid)
		}
	}
}
