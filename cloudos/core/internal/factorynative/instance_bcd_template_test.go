package factorynative

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"os"
	"strings"
	"testing"
)

func TestInstanceBCDUnapprovedLocalTemplate(t *testing.T) {
	if data, err := localizePinnedInstanceBCD([]byte("not an approved hive"), profile{}); data != nil || err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatalf("expected digest rejection before parsing, got %v", err)
	}
}

func TestMigratedColdTemplateRebindsGPT(t *testing.T) {
	path := os.Getenv("FACTORY_TEST_INSTANCE_BCD")
	if path == "" {
		t.Skip("requires offline legacy cold BCD")
	}
	cold, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	registered := fixtureProfile(t)
	localized, err := localizeLegacyColdBCD(cold, registered)
	if err != nil {
		t.Fatal(err)
	}
	target := InstanceBCDTarget{registered.disk, registered.esp, registered.cache, strings.Repeat("a", 32), strings.Repeat("b", 32)}
	instance, err := PrepareInstanceBCD(localized, target)
	if err != nil {
		t.Fatal(err)
	}
	hive, err := openHive(instance)
	if err != nil {
		t.Fatal(err)
	}
	resume, err := hive.readElement("{02871c8c-eedd-11f1-b1ac-fe8452cc1b6f}", "11000001")
	if err != nil || !activeBCDDevice(resume.data, registered, 0) {
		t.Fatal("unreferenced resume device kept the old path or GPT", err)
	}
	memtest, err := hive.readElement("{b2721d73-1db4-4c62-bf78-c548a880142d}", "11000001")
	if err != nil || !qualifiedBCD(memtest.data, registered.disk, registered.esp) {
		t.Fatal("memory tester kept the old ESP", err)
	}
}

func TestInstanceBCDTemplateSelection(t *testing.T) {
	readSample := func(variable string) []byte {
		t.Helper()
		path := os.Getenv(variable)
		if path == "" {
			t.Skipf("set %s to the offline QA fixture", variable)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	factory, registered := migratedBCDFixture(t, readSample("FACTORY_TEST_INSTANCE_RESUME_BCD"))
	cold := readSample("FACTORY_TEST_INSTANCE_BCD")
	factoryHash, coldHash := sha256.Sum256(factory), sha256.Sum256(cold)
	target := InstanceBCDTarget{DiskGUID: registered.disk, ESPPartUUID: registered.esp, CachePartUUID: registered.cache, PoolID: strings.Repeat("a", 32), InstanceID: strings.Repeat("b", 32)}
	unexpectedRead := func() ([]byte, error) {
		t.Fatal("ineligible request accessed the local fallback")
		return nil, nil
	}
	wrongDisk := target
	wrongDisk.DiskGUID[0] ^= 1
	if _, err := selectInstanceBCDTemplate(factory, wrongDisk, unexpectedRead); err == nil {
		t.Fatal("used fallback despite incorrect factory GPT binding")
	}
	if _, err := selectInstanceBCDTemplate(nil, target, unexpectedRead); err == nil {
		t.Fatal("used fallback without a valid factory BCD")
	}
	if _, err := PrepareInstanceBCD(factory, target); err == nil {
		t.Fatal("factory recovery overrides must still be rejected")
	}
	migratedCold, _ := migratedBCDFixture(t, cold)
	if _, err := PrepareInstanceBCD(migratedCold, target); err == nil {
		t.Fatal("fixture does not exercise GPT localization")
	}
	changed := bytes.Clone(cold)
	changed[512] ^= 1
	for _, fault := range []struct {
		name string
		data []byte
		err  error
		want string
	}{{"missing", nil, os.ErrNotExist, instanceColdBCDPath}, {"changed", changed, nil, "SHA-256"}} {
		t.Run(fault.name, func(t *testing.T) {
			got, err := selectInstanceBCDTemplate(factory, target, func() ([]byte, error) { return fault.data, fault.err })
			if got != nil || err == nil || !strings.Contains(err.Error(), fault.want) || (fault.err != nil && !errors.Is(err, fault.err)) {
				t.Fatalf("expected explicit %s refusal, got %v", fault.name, err)
			}
		})
	}
	load := func() ([]byte, error) { return cold, nil }
	localized, err := selectInstanceBCDTemplate(factory, target, load)
	if err != nil {
		t.Fatal(err)
	}
	instance, err := PrepareInstanceBCD(localized, target)
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyInstanceBCD(instance, target); err != nil {
		t.Fatal(err)
	}
	hive, err := openHive(instance)
	if err != nil {
		t.Fatal(err)
	}
	memtest, err := hive.readElement("{b2721d73-1db4-4c62-bf78-c548a880142d}", "11000001")
	if err != nil || !qualifiedBCD(memtest.data, registered.disk, registered.esp) {
		t.Fatal("memory tester still refers to the source ESP")
	}
	resume, err := hive.readElement("{02871c8c-eedd-11f1-b1ac-fe8452cc1b6f}", "11000001")
	if err != nil || !activeBCDDevice(resume.data, registered, 0) {
		t.Fatal("unreferenced resume object still refers to the source GPT")
	}
	deploy, err := selectInstanceBCDTemplate(factory, target, load)
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyInstanceBCDCopy(deploy, instance, target); err != nil {
		t.Fatalf("deploy could not reproduce import: %v", err)
	}
	newFactory := bytes.Clone(localized)
	newFactory[512] ^= 1
	preferred, err := selectInstanceBCDTemplate(newFactory, target, unexpectedRead)
	if err != nil || !bytes.Equal(preferred, newFactory) || VerifyInstanceBCDCopy(preferred, instance, target) == nil {
		t.Fatal("changed preferred template was ignored or accepted for an old instance")
	}
	if sha256.Sum256(factory) != factoryHash || sha256.Sum256(cold) != coldHash {
		t.Fatal("template source was modified")
	}
}
