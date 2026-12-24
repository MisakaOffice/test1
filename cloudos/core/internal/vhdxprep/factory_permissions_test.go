package vhdxprep

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"clouddesktop/cloudos/core/internal/factorynative"
)

func TestFactoryPermissionsValidatesMaintenanceInputs(t *testing.T) {
	config := Config{Operation: "protect-factory-cache", ESP: "s:", Cache: "p:", FactoryProfile: `R:\Factory\enrolled.json`,
		ProfileSHA256: strings.Repeat("a", 64), BackupDir: `R:\Backup`}
	if actual, err := validateConfig(config); err != nil || actual.Cache != "P:" || actual.Apply {
		t.Fatalf("dry run: %+v, %v", actual, err)
	}
	for _, change := range []func(*Config){
		func(config *Config) { config.Apply = true },
		func(config *Config) { config.BackupDir = `R:\Backup\..\Elsewhere` },
		func(config *Config) { config.FactoryProfile = `\\server\share\enrolled.json` },
		func(config *Config) { config.BackupDir = `P:\Backup` },
		func(config *Config) { config.ProfileSHA256 = "unknown" },
		func(config *Config) { config.DiskGUID = testDisk },
	} {
		invalid := config
		change(&invalid)
		if _, err := validateConfig(invalid); err == nil {
			t.Fatalf("accepted invalid config %+v", invalid)
		}
	}
}

func TestFactoryDACLMatchesLinuxSealPolicy(t *testing.T) {
	owner := []byte{1, 1, 0, 0, 0, 0, 0, 5, 18, 0, 0, 0}
	descriptor := make([]byte, 20)
	descriptor[0] = 1
	le.PutUint16(descriptor[2:], 0x9004)
	le.PutUint32(descriptor[4:], 20)
	le.PutUint32(descriptor[16:], uint32(20+len(owner)))
	descriptor = append(descriptor, owner...)
	dacl := protectedFactoryAccess("S-1-5-18").DACL
	descriptor = append(descriptor, dacl...)
	if err := factorynative.CheckWindowsReadOnlyDescriptor(descriptor); err != nil {
		t.Fatalf("provisioned ACL is incompatible with Linux seal: %v", err)
	}
	for offset, count := 8, 0; offset < len(dacl); count++ {
		if dacl[offset+1] != 0 {
			t.Fatalf("ACE %d unexpectedly inherits", count)
		}
		offset += int(le.Uint16(dacl[offset+2:]))
	}
}

func TestFactorySMBIOSRejectsAmbiguousMachineIdentity(t *testing.T) {
	typeOne := make([]byte, 24)
	typeOne[0], typeOne[1] = 1, 24
	copy(typeOne[8:], []byte{0x78, 0x56, 0x34, 0x12, 0xab, 0x90, 0xef, 0xcd, 0x88, 0x99, 0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff})
	entry := append(typeOne, 0, 0)
	build := func(records []byte, minor byte) []byte {
		header := []byte{0, 2, minor, 0, 0, 0, 0, 0}
		le.PutUint32(header[4:], uint32(len(records)+6))
		return append(append(header, records...), 127, 4, 0xff, 0xff, 0, 0)
	}
	if guid, err := smbiosUUID(build(entry, 6)); err != nil || guid != "12345678-90ab-cdef-8899-aabbccddeeff" {
		t.Fatalf("SMBIOS UUID %q: %v", guid, err)
	}
	for _, invalid := range [][]byte{build(entry, 5), build(append(bytes.Clone(entry), entry...), 6), build(nil, 6), build(entry, 6)[:12]} {
		if _, err := smbiosUUID(invalid); err == nil {
			t.Fatal("accepted ambiguous or malformed SMBIOS source")
		}
	}
}

func TestFactoryProfileMustMatchIndependentlyTrustedDigest(t *testing.T) {
	data := []byte(`{"schemaVersion":1,"systemId":"win10-ltsc","name":"Windows LTSC","machineUuid":"8c4e9d36-d62c-4439-b082-f70d06bbe98b","diskGuid":"` + testDisk + `","espPartUuid":"` + testESP + `","cachePartUuid":"` + testCache + `","baseSha256":"` + strings.Repeat("a", 64) + `","blankSha256":"` + strings.Repeat("b", 64) + `"}`)
	expected := fmt.Sprintf("%x", sha256.Sum256(data))
	if enrolled, err := trustedFactoryProfile(data, expected); err != nil || enrolled.DiskGUID != testDisk || enrolled.BaseSHA256[0] != 0xaa {
		t.Fatalf("unexpected enrollment: %+v, %v", enrolled, err)
	}
	if _, err := trustedFactoryProfile(append(bytes.Clone(data), ' '), expected); err == nil {
		t.Fatal("accepted registration that did not match trusted digest")
	}
	malformed := bytes.Replace(data, []byte(`"schemaVersion":1`), []byte(`"schemaVersion":1,"schemaVersion":1`), 1)
	if _, err := trustedFactoryProfile(malformed, fmt.Sprintf("%x", sha256.Sum256(malformed))); err == nil {
		t.Fatal("accepted ambiguous registration despite matching digest")
	}
}

func TestFactoryImageHashCoversFullRegisteredFile(t *testing.T) {
	data := make([]byte, 4<<20)
	expected := sha256.Sum256(data)
	if err := verifyFactoryImage(context.Background(), bytes.NewReader(data), int64(len(data)), expected); err != nil {
		t.Fatal(err)
	}
	data[len(data)-1] = 1
	if err := verifyFactoryImage(context.Background(), bytes.NewReader(data), int64(len(data)), expected); err == nil {
		t.Fatal("accepted image with changed payload")
	}
}

func TestFactoryACLTransactionStagesBackupBeforeWritesAndRollsBack(t *testing.T) {
	var originals [5]accessState
	var desired [5]accessState
	for index := range originals {
		originals[index] = accessState{DACL: []byte{byte(index + 1)}}
		desired[index] = accessState{DACL: []byte{byte(index + 1), 42}, Protected: true}
	}
	for _, fixture := range []struct {
		name                                              string
		failBackup, failReadback, failRollback, failFinal bool
		writes                                            []int
	}{
		{"backup failure", true, false, false, false, nil},
		{"success", false, false, false, false, []int{2, 1, 0, 4, 3}},
		{"readback failure", false, true, false, false, []int{2, 1, 0, 0, 1, 2}},
		{"rollback failure", false, true, true, false, []int{2, 1, 0, 0, 1, 2}},
		{"final identity failure", false, false, false, true, []int{2, 1, 0, 4, 3, 0, 1, 2, 3, 4}},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			current := originals
			var writes []int
			var saved bool
			ops := aclOperations{
				finalize: func() error {
					if fixture.failFinal {
						return errors.New("injected identity change")
					}
					return nil
				},
				read: func(index int) (accessState, error) {
					if fixture.failReadback && index == 0 && current[index].Protected {
						return accessState{}, errors.New("injected readback error")
					}
					return current[index], nil
				},
				set: func(index int, value accessState) error {
					if !saved {
						t.Fatal("wrote before backup was durable")
					}
					writes = append(writes, index)
					if fixture.failRollback && index == 1 && !value.Protected {
						return errors.New("injected rollback error")
					}
					current[index] = value
					return nil
				},
			}
			err := changeFactoryDACLs(context.Background(), originals, desired, func() error {
				if fixture.failBackup {
					return errors.New("backup unavailable")
				}
				saved = true
				return nil
			}, ops)
			if (err != nil) != (fixture.failBackup || fixture.failReadback || fixture.failFinal) || !reflect.DeepEqual(writes, fixture.writes) {
				t.Fatalf("writes=%v, error=%v", writes, err)
			}
			if (fixture.failReadback || fixture.failFinal) && !fixture.failRollback && !reflect.DeepEqual(current, originals) {
				t.Fatal("rollback did not restore original descriptors")
			}
			if fixture.failRollback && !strings.Contains(fmt.Sprint(err), "rollback could not be verified") {
				t.Fatalf("failed open after incomplete rollback: %v", err)
			}
		})
	}
}
