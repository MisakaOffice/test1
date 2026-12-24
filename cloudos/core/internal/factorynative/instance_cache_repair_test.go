package factorynative

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"clouddesktop/cloudos/core/internal/defaultboot"
	"clouddesktop/cloudos/core/internal/systemcatalog"
)

func TestStandaloneCacheRepairTargetUsesDefaultWindowsBoot(t *testing.T) {
	root := t.TempDir()
	catalog := systemcatalog.Catalog{Dir: filepath.Join(root, "control"), BackingDir: filepath.Join(root, "pool")}
	id := enrolledWindowsInstance(t, catalog)
	verify := func(_ string, row systemcatalog.Instance, files map[systemcatalog.Role]*os.File) (string, error) {
		return "Boot0007", verifyInstanceBootChain(row.DefaultSlot, files)
	}
	if err := selectWindowsMode(t.Context(), catalog, id, "persist", verify); err != nil {
		t.Fatal(err)
	}
	poolID := strings.Repeat("a", 32)
	cfg := defaultboot.Config{
		Kind: defaultboot.KindWindows, InstanceID: id, PoolID: poolID, Slot: "v0",
		Mode: defaultboot.ModePersist, TimeoutMS: defaultboot.DefaultTimeoutMS, Label: "Windows",
	}

	target, ok, err := standaloneCacheRepairTarget(nil, cfg, true, catalog)
	if err != nil || !ok {
		t.Fatalf("default Windows boot was not accepted: %v %v", ok, err)
	}
	if target.InstanceID != id || target.PoolID != poolID || target.FirmwareEntry != "" {
		t.Fatalf("unexpected default boot repair target: %+v", target)
	}

	pending := &systemcatalog.WindowsBootReceipt{
		InstanceID: strings.Repeat("b", 32), Token: strings.Repeat("c", 32), FirmwareEntry: "Boot0009",
		Mode: "persist", PoolID: strings.Repeat("d", 32),
	}
	target, ok, err = standaloneCacheRepairTarget(pending, cfg, true, catalog)
	if err != nil || !ok || target.InstanceID != pending.InstanceID || target.PoolID != pending.PoolID || target.FirmwareEntry != pending.FirmwareEntry {
		t.Fatalf("pending boot receipt did not take precedence: %+v %v %v", target, ok, err)
	}
	if _, ok, err := standaloneCacheRepairTarget(&systemcatalog.WindowsBootReceipt{InstanceID: pending.InstanceID}, cfg, true, catalog); err == nil || ok {
		t.Fatalf("malformed pending boot receipt was ignored: %v %v", ok, err)
	}

	for name, test := range map[string]struct {
		cfg        defaultboot.Config
		configured bool
	}{
		"not configured": {cfg: cfg},
		"linux default":  {cfg: defaultboot.Config{Kind: defaultboot.KindLinux, InstanceID: id, Slot: "v0", Mode: defaultboot.ModePersist, TimeoutMS: defaultboot.DefaultTimeoutMS, Label: "Linux"}, configured: true},
		"restore mode":   {cfg: defaultboot.Config{Kind: defaultboot.KindWindows, InstanceID: id, PoolID: poolID, Slot: "v0", Mode: defaultboot.ModeRestore, TimeoutMS: defaultboot.DefaultTimeoutMS, Label: "Windows"}, configured: true},
		"unknown system": {cfg: defaultboot.Config{Kind: defaultboot.KindWindows, InstanceID: strings.Repeat("e", 32), PoolID: poolID, Slot: "v0", Mode: defaultboot.ModePersist, TimeoutMS: defaultboot.DefaultTimeoutMS, Label: "Windows"}, configured: true},
	} {
		if _, ok, err := standaloneCacheRepairTarget(nil, test.cfg, test.configured, catalog); err != nil || ok {
			t.Fatalf("%s: accepted unusable default boot: %v %v", name, ok, err)
		}
	}
}
