package factorynative

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"clouddesktop/cloudos/core/internal/disklayout"
	"clouddesktop/cloudos/core/internal/imagebundle"
	"clouddesktop/cloudos/core/internal/systemcatalog"
)

func TestStandaloneWindowsAssets(t *testing.T) {
	registered, disk, _ := testSeal(t)
	id := disklayout.Identity{DiskGUID: registered.disk.String(), ESPPARTUUID: registered.esp.String(), CloudPARTUUID: disk.table.parts[2].id.String(), CachePARTUUID: registered.cache.String()}
	if _, err := standaloneProfile(id, disk.table); err != nil {
		t.Fatal(err)
	}
	for _, key := range []*string{&id.DiskGUID, &id.ESPPARTUUID, &id.CloudPARTUUID, &id.CachePARTUUID} {
		before := *key
		*key = "00000000-0000-0000-0000-000000000000"
		if _, err := standaloneProfile(id, disk.table); err == nil {
			t.Fatal("accepted unbound partition")
		}
		*key = before
	}
	if err := verifyStandaloneManager([]byte("changed"), ""); err == nil {
		t.Fatal("accepted unpinned manager")
	}
	if err := verifyStandaloneManager([]byte("invalid"), fmt.Sprintf("%x", sha256.Sum256([]byte("invalid")))); err == nil {
		t.Fatal("accepted invalid PE")
	}
}

func TestStandaloneInstalledGPT(t *testing.T) {
	for _, name := range []string{"FACTORY_TEST_GPT", "FACTORY_TEST_INSTANCE_BCD", "FACTORY_TEST_EFI"} {
		if os.Getenv(name) == "" {
			t.Skip("requires offline GPT, cold BCD and boot manager samples")
		}
	}
	image, err := os.Open(os.Getenv("FACTORY_TEST_GPT"))
	if err != nil {
		t.Fatal(err)
	}
	defer image.Close()
	stat, err := image.Stat()
	if err != nil || !stat.Mode().IsRegular() {
		t.Fatal("not an offline image", err)
	}
	disk, err := readGPT(image, uint64(stat.Size()), 512)
	if err != nil || len(disk.parts) != 4 {
		t.Fatal("not a CloudOS installation", err)
	}
	id := disklayout.Identity{DiskGUID: disk.id.String(), ESPPARTUUID: disk.parts[0].id.String(), CloudPARTUUID: disk.parts[2].id.String(), CachePARTUUID: disk.parts[3].id.String()}
	registered, err := standaloneProfile(id, disk)
	if err != nil {
		t.Fatal(err)
	}
	manager, err := os.ReadFile(os.Getenv("FACTORY_TEST_EFI"))
	if err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(manager))
	if err := verifyStandaloneManager(manager, digest); err != nil {
		t.Fatal(err)
	}
	manager[len(manager)-1] ^= 1
	if err := verifyStandaloneManager(manager, digest); err == nil {
		t.Fatal("accepted tampered manager")
	}
	manager[len(manager)-1] ^= 1
	cold, err := os.ReadFile(os.Getenv("FACTORY_TEST_INSTANCE_BCD"))
	if err != nil {
		t.Fatal(err)
	}
	template, err := localizePinnedInstanceBCD(cold, registered)
	if err != nil {
		t.Fatal(err)
	}
	target := InstanceBCDTarget{registered.disk, registered.esp, registered.cache, strings.Repeat("a", 32), strings.Repeat("b", 32)}
	bcd, err := PrepareInstanceBCD(template, target)
	if err != nil || VerifyInstanceBCDCopy(template, bcd, target) != nil {
		t.Fatal("could not bind BCD to installed disk", err)
	}
	target.InstanceID = strings.Repeat("c", 32)
	if VerifyInstanceBCDCopy(template, bcd, target) == nil {
		t.Fatal("foreign instance accepted")
	}
	if path := os.Getenv("FACTORY_TEST_INSTANCE_BUNDLE"); path != "" {
		t.Run("bundle", func(t *testing.T) {
			verifyOfflineWindowsBundle(t, path, registered, template, manager)
		})
	}
}

func verifyOfflineWindowsBundle(t *testing.T, path string, registered profile, template, manager []byte) {
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		t.Fatal("expected offline bundle", err)
	}
	source := imagebundle.Source{Reader: file, Size: info.Size()}
	manifest, err := imagebundle.Preview(t.Context(), source, imagebundle.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := validateInstanceManifest(manifest); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	catalog := systemcatalog.Catalog{Dir: filepath.Join(root, "control"), BackingDir: filepath.Join(root, "pool")}
	var target InstanceBCDTarget
	row, err := catalog.ImportPreparedWindowsBundle(t.Context(), source, manifest, "Offline Windows", func(pool, id, stage string) ([]systemcatalog.Artifact, error) {
		target = InstanceBCDTarget{registered.disk, registered.esp, registered.cache, pool, id}
		return writeInstanceAssets(t.Context(), stage, manifest, target, template)
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("imported %s %s r%d from %d bytes", manifest.SystemID, row.DefaultSlot, row.V1Revision, info.Size())
	view, err := catalog.Inventory()
	if err != nil || len(view.Systems) != 1 || view.Systems[0].BootState != "deployment-needed" {
		t.Fatal(view, err)
	}
	esp := espFixtureRoot(t)
	if err := esp.Mkdir("EFI", 0700); err != nil {
		t.Fatal(err)
	}
	loader := func(*os.Root) ([]byte, error) { return manager, nil }
	err = catalog.WithBootDeployment(row.InstanceID, func(pool string, instance systemcatalog.Instance, files map[systemcatalog.Role]*os.File, reserve func() error) error {
		if pool != target.PoolID {
			t.Fatal("wrong pool")
		}
		if err := verifyInstanceBootFiles(target, instance, files); err != nil {
			return err
		}
		bcd, err := PrepareInstanceBCD(template, target)
		if err != nil {
			return err
		}
		if err := reserve(); err != nil {
			return err
		}
		return deployInstanceWithManager(t.Context(), esp, target, instance, bcd, loader)
	})
	if err != nil {
		t.Fatal(err)
	}
	verify := func(_ string, instance systemcatalog.Instance, files map[systemcatalog.Role]*os.File) (string, error) {
		if err := verifyInstanceBootFiles(target, instance, files); err != nil {
			return "", err
		}
		return "Boot0007", verifyInstanceWithManager(esp, target, instance, loader)
	}
	if _, err := prepareInstanceBoot(t.Context(), catalog, row.InstanceID, "restore", verify, nil, nil); err != nil {
		t.Fatal(err)
	}
	if ok, err := reconcileWindowsReturn(t.Context(), catalog, row.InstanceID); err != nil || !ok {
		t.Fatal("return", ok, err)
	}
}
