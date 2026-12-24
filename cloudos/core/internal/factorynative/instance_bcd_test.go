package factorynative

import (
	"bytes"
	"crypto/sha256"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

func TestInstanceBCDPathRejectsUnmanagedNames(t *testing.T) {
	pool, instance := strings.Repeat("a", 32), strings.Repeat("b", 32)
	want := `\CloudOS\Systems\Windows-` + instance + `\active.vhdx`
	if path, err := InstanceBCDActivePath(pool, instance); err != nil || path != want {
		t.Fatalf("path=%q err=%v", path, err)
	}
	if path, err := InstanceBCDActivePath(strings.Repeat("c", 32), instance); err != nil || path != want {
		t.Fatalf("pool ID leaked into boot path: %q, %v", path, err)
	}
	for _, invalid := range []string{"", "../outside", `\\host\disk`, strings.ToUpper(instance), instance + ":stream", strings.Repeat("0", 32), instance + "."} {
		if _, err := InstanceBCDActivePath(pool, invalid); err == nil {
			t.Errorf("accepted instance ID %q", invalid)
		}
		if _, err := InstanceBCDActivePath(invalid, instance); err == nil {
			t.Errorf("accepted pool ID %q", invalid)
		}
	}
}

func TestInstanceBCDInheritanceRejectsCyclesAndExcessDepth(t *testing.T) {
	shared := map[uint32][]uint32{1: {2, 3}, 2: {4}, 3: {4}}
	if err := checkInstanceInheritance(shared); err != nil {
		t.Fatalf("rejected an acyclic shared dependency: %v", err)
	}
	shared[4] = []uint32{2}
	if err := checkInstanceInheritance(shared); err == nil {
		t.Fatal("accepted an indirect inheritance cycle")
	}
	chain := make(map[uint32][]uint32)
	for object := uint32(1); object < 16; object++ {
		chain[object] = []uint32{object + 1}
	}
	if err := checkInstanceInheritance(chain); err != nil {
		t.Fatalf("rejected inheritance at the depth limit: %v", err)
	}
	chain[16] = []uint32{17}
	if err := checkInstanceInheritance(chain); err == nil {
		t.Fatal("accepted inheritance over the depth limit")
	}
}

func TestMigrateFactoryBCD(t *testing.T) {
	for _, variable := range []string{"FACTORY_TEST_INSTANCE_BCD", "FACTORY_TEST_INSTANCE_RESUME_BCD"} {
		t.Run(variable, func(t *testing.T) {
			if os.Getenv(variable) == "" {
				t.Skip("requires offline legacy BCD fixture")
			}
			data, err := os.ReadFile(os.Getenv(variable))
			if err != nil {
				t.Fatal(err)
			}
			before := sha256.Sum256(data)
			origin, err := legacyFactoryIdentity(data)
			if err != nil {
				t.Fatal(err)
			}
			for _, pair := range [][2]string{{"not-a-guid", origin.cache.String()}, {origin.esp.String(), origin.cache.String()}, {origin.disk.String(), origin.esp.String()}} {
				if _, err := MigrateFactoryBCD(data, pair[0], pair[1]); err == nil {
					t.Fatal("accepted incorrect identities")
				}
			}
			migrated, err := MigrateFactoryBCD(data, origin.disk.String(), origin.cache.Braced())
			if err != nil || sha256.Sum256(data) != before {
				t.Fatal("migration failed or changed input", err)
			}
			for _, template := range [][]byte{data, migrated} {
				converted, id, err := distributionTemplate(template)
				if err != nil || id != origin || !bytes.Equal(converted, migrated) {
					t.Fatal("unexpected distribution BCD conversion", err)
				}
			}
			hive, err := openHive(migrated)
			if err != nil {
				t.Fatal(err)
			}
			if err := checkBCDWithDevice(origin, hive.readElement, func(data []byte, registered profile, locate uint32) bool {
				root, ok := bcdDeviceRoot(data, registered, locate)
				return ok && bytes.Equal(data[root+88:], encodeEFI(`\CloudOS\Systems\Windows-factory\active.vhdx`+"\x00"))
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := MigrateFactoryBCD(migrated, origin.disk.String(), origin.cache.String()); err == nil {
				t.Fatal("new layout accepted as legacy")
			}
			if variable == "FACTORY_TEST_INSTANCE_BCD" {
				resume, err := hive.readElement("{02871c8c-eedd-11f1-b1ac-fe8452cc1b6f}", "11000001")
				if err != nil || !activeBCDDevice(resume.data, origin, 0) {
					t.Fatal("cold template resume device was not migrated", err)
				}
			}
			original, err := openHive(data)
			if err != nil {
				t.Fatal(err)
			}
			def, _ := original.readElement(managerID, "23000003")
			loader, _, _ := takeEFIText(def.data)
			device, err := original.readElement(loader, "21000001")
			if err != nil {
				t.Fatal(err)
			}
			device.data[len(device.data)-4] ^= 1
			if _, err := MigrateFactoryBCD(data, origin.disk.String(), origin.cache.String()); err == nil {
				t.Fatal("mismatched legacy osdevice accepted")
			}
		})
	}
}

func migratedBCDFixture(t *testing.T, legacy []byte) ([]byte, profile) {
	t.Helper()
	origin, err := legacyFactoryIdentity(legacy)
	if err != nil {
		t.Fatal(err)
	}
	migrated, err := MigrateFactoryBCD(legacy, origin.disk.String(), origin.cache.String())
	if err != nil {
		t.Fatal(err)
	}
	return migrated, origin
}

func TestInstanceBCDRealColdBootTemplateCopiesOnlyDevices(t *testing.T) {
	name := os.Getenv("FACTORY_TEST_INSTANCE_BCD")
	if name == "" {
		t.Skip("set FACTORY_TEST_INSTANCE_BCD to an offline real cold-boot BCD copy")
	}
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	before := sha256.Sum256(data)
	data, origin := migratedBCDFixture(t, data)
	migratedHash := sha256.Sum256(data)
	t.Logf("cold source SHA-256 %x; disk %s, ESP %s, cache %s", before, origin.disk.Braced(), origin.esp.Braced(), origin.cache.Braced())
	alpha := InstanceBCDTarget{DiskGUID: origin.disk, ESPPartUUID: origin.esp, CachePartUUID: origin.cache, PoolID: strings.Repeat("a", 32), InstanceID: strings.Repeat("b", 32)}
	beta := alpha
	beta.InstanceID = strings.Repeat("c", 32)
	alphaBCD, err := PrepareInstanceBCD(data, alpha)
	if err != nil {
		t.Fatal(err)
	}
	betaBCD, err := PrepareInstanceBCD(data, beta)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(alphaBCD, betaBCD) || sha256.Sum256(data) != migratedHash {
		t.Fatal("siblings alias each other or changed the input")
	}
	for _, candidate := range [][]byte{alphaBCD, betaBCD} {
		assertOnlyInstanceValuesChanged(t, data, candidate)
	}
	mixed := bytes.Clone(alphaBCD)
	mixedHive, err := openHive(mixed)
	if err != nil {
		t.Fatal(err)
	}
	loaderValue, err := mixedHive.readElement(managerID, "23000003")
	if err != nil {
		t.Fatal(err)
	}
	loader, _, _ := takeEFIText(loaderValue.data)
	osDevice, err := mixedHive.readElement(loader, "21000001")
	if err != nil {
		t.Fatal(err)
	}
	betaPath, err := InstanceBCDActivePath(beta.PoolID, beta.InstanceID)
	if err != nil {
		t.Fatal(err)
	}
	copy(osDevice.data[190:], encodeEFI(betaPath+"\x00"))
	if VerifyInstanceBCD(mixed, alpha) == nil || VerifyInstanceBCD(mixed, beta) == nil {
		t.Fatal("accepted mismatched device and osdevice")
	}
	for _, pair := range []struct {
		image      []byte
		own, other InstanceBCDTarget
	}{{alphaBCD, alpha, beta}, {betaBCD, beta, alpha}} {
		if err := VerifyInstanceBCD(pair.image, pair.own); err != nil {
			t.Fatal(err)
		}
		if err := VerifyInstanceBCD(pair.image, pair.other); err == nil {
			t.Fatal("accepted sibling loader bindings")
		}
		if err := VerifyInstanceBCDCopy(data, pair.image, pair.own); err != nil {
			t.Fatal(err)
		}
		changed := bytes.Clone(pair.image)
		changed[512] ^= 1
		if err := VerifyInstanceBCDCopy(data, changed, pair.own); err == nil {
			t.Fatal("accepted unrelated changed bytes")
		}
	}
	wrong := alpha
	wrong.PoolID = strings.Repeat("d", 32)
	if VerifyInstanceBCD(alphaBCD, wrong) == nil {
		t.Fatal("accepted wrong pool binding")
	}
	wrong = alpha
	wrong.CachePartUUID[0] ^= 1
	if _, err := PrepareInstanceBCD(data, wrong); err == nil {
		t.Fatal("accepted the wrong cache identity")
	}
	wrong = alpha
	wrong.ESPPartUUID[0] ^= 1
	if _, err := PrepareInstanceBCD(data, wrong); err == nil {
		t.Fatal("accepted the wrong ESP identity")
	}
	wrong = alpha
	wrong.DiskGUID[0] ^= 1
	if _, err := PrepareInstanceBCD(data, wrong); err == nil {
		t.Fatal("accepted the wrong disk identity")
	}
	if _, err := PrepareInstanceBCD(alphaBCD, beta); err == nil {
		t.Fatal("accepted an already-retargeted store as a legacy template")
	}
	dirty := bytes.Clone(data)
	dirty[4] ^= 1
	if _, err := PrepareInstanceBCD(dirty, alpha); err == nil {
		t.Fatal("accepted a dirty hive")
	}
	if original, err := os.ReadFile(name); err != nil || sha256.Sum256(original) != before {
		t.Fatalf("fixture changed on disk: %v", err)
	}
	if runtime.GOOS == "windows" {
		t.Run("Microsoft BCDEdit offline readback", func(t *testing.T) {
			tool, err := exec.LookPath("bcdedit.exe")
			if err != nil {
				t.Skip("bcdedit.exe not available")
			}
			for index, image := range [][]byte{alphaBCD, betaBCD} {
				path := filepath.Join(t.TempDir(), "instance-"+strconv.Itoa(index)+".bcd")
				if err := os.WriteFile(path, image, 0600); err != nil {
					t.Fatal(err)
				}
				out, err := exec.CommandContext(t.Context(), tool, "/store", path, "/enum", "{default}", "/v").CombinedOutput()
				if err != nil || !bytes.Contains(out, []byte("locate=custom:12000002")) || !bytes.Contains(out, []byte("locate=custom:22000002")) {
					t.Fatalf("BCDEdit did not parse both loader devices: %v\n%s", err, out)
				}
				readback, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				target := []InstanceBCDTarget{alpha, beta}[index]
				if err := VerifyInstanceBCD(readback, target); err != nil {
					t.Fatalf("Windows registry flush changed the instance binding: %v", err)
				}
			}
		})
	}
}

func assertOnlyInstanceValuesChanged(t *testing.T, original, copyData []byte) {
	t.Helper()
	hive, err := openHive(original)
	if err != nil {
		t.Fatal(err)
	}
	loaderValue, err := hive.readElement(managerID, "23000003")
	if err != nil {
		t.Fatal(err)
	}
	loader, _, _ := takeEFIText(loaderValue.data)
	allowed := map[int]bool{}
	for _, start := range []int{40, 508} {
		for index := start; index < start+4; index++ {
			allowed[index] = true
		}
	}
	for _, field := range []string{"11000001", "21000001"} {
		offset, err := hive.elementValueCell(loader, field)
		if err != nil {
			t.Fatal(err)
		}
		start := instanceHiveBase + int(offset) + 8
		for index := start; index < start+8; index++ {
			allowed[index] = true
		}
	}
	if len(copyData) != len(original)+instanceHiveBase {
		t.Fatal("unexpected hive size")
	}
	for index, value := range original {
		if copyData[index] != value && !allowed[index] {
			t.Fatalf("unrelated original hive byte changed at %#x", index)
		}
	}
}

func TestInstanceBCDRealTemplateWithResumeIsRefused(t *testing.T) {
	name := os.Getenv("FACTORY_TEST_INSTANCE_RESUME_BCD")
	if name == "" {
		t.Skip("set FACTORY_TEST_INSTANCE_RESUME_BCD to an offline real BCD with a resume entry")
	}
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	migrated, origin := migratedBCDFixture(t, data)
	target := InstanceBCDTarget{DiskGUID: origin.disk, ESPPartUUID: origin.esp, CachePartUUID: origin.cache, PoolID: strings.Repeat("a", 32), InstanceID: strings.Repeat("b", 32)}
	before := sha256.Sum256(data)
	if _, err := PrepareInstanceBCD(migrated, target); err == nil || !strings.Contains(err.Error(), "23000006") {
		t.Fatalf("expected an explicit resume-path refusal, got %v", err)
	} else {
		t.Logf("source SHA-256 %x; disk %s, ESP %s, cache %s: %v", before, origin.disk.Braced(), origin.esp.Braced(), origin.cache.Braced(), err)
	}
	if original, err := os.ReadFile(name); err != nil || sha256.Sum256(original) != before || sha256.Sum256(data) != before {
		t.Fatalf("refused source changed: %v", err)
	}
}
