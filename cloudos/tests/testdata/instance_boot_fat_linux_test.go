package factorynative

import (
	"crypto/sha256"
	"fmt"
	"os"
	"strings"
	"testing"

	"clouddesktop/cloudos/core/internal/systemcatalog"
)

func TestInstanceQAFAT32Deployment(t *testing.T) {
	if os.Getenv("INSTANCE_BOOT_QA_FAT") != "guest-ram-loop" {
		t.Skip("only run in the disposable initramfs")
	}
	backing, err := readText("/sys/block/loop0/loop/backing_file")
	if err != nil || backing != "/tmp/esp.raw" {
		t.Fatalf("unexpected loop backing %q: %v", backing, err)
	}
	dev, err := readText("/sys/block/loop0/dev")
	if err != nil {
		t.Fatal(err)
	}
	template, err := os.ReadFile(os.Getenv("FACTORY_TEST_INSTANCE_BCD"))
	if err != nil {
		t.Fatal(err)
	}
	origin, err := bcdTemplateIdentity(template)
	if err != nil {
		t.Fatal(err)
	}
	target := InstanceBCDTarget{origin.disk, origin.esp, origin.cache, strings.Repeat("a", 32), strings.Repeat("b", 32)}
	bcd, err := PrepareInstanceBCD(template, target)
	if err != nil {
		t.Fatal(err)
	}
	instance := systemcatalog.Instance{InstanceID: target.InstanceID, OSType: "windows", Artifacts: []systemcatalog.Artifact{{
		Role: systemcatalog.RoleBootConfig, Name: "instance.bcd", Bytes: int64(len(bcd)), SHA256: fmt.Sprintf("%x", sha256.Sum256(bcd)),
	}}}
	part := blockPartition{path: "/dev/loop0", dev: dev}
	for attempt := 1; attempt <= 2; attempt++ {
		err = withOfflineESP(t.Context(), part, true, func(root *os.Root) error {
			return deployInstanceESPRoot(t.Context(), root, target, instance, bcd)
		})
		if err != nil {
			t.Fatalf("RW deploy %d: %v", attempt, err)
		}
		err = withOfflineESP(t.Context(), part, false, func(root *os.Root) error {
			return verifyInstanceESPRoot(root, target, instance)
		})
		if err != nil {
			t.Fatalf("RO remount and readback %d: %v", attempt, err)
		}
		t.Logf("FAT32 publication %d verified after unmount and read-only remount", attempt)
	}
}
