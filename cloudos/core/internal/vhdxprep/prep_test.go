package vhdxprep

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
)

const (
	testDisk    = "929cac76-086f-4526-b729-2de7332cb662"
	testESP     = "2ae6de26-7889-4434-b3e5-1c7ee1b998a7"
	testCache   = "48597150-c745-4fc4-b046-7762c3d6169e"
	testWindows = "cd72f021-2d19-495d-beef-0f76bc283bd1"
	testLoader  = "acce79d0-5eca-4637-b856-0f97c98c593a"
	testBaseKey = "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"
)

func exampleConfig() Config {
	return Config{DiskGUID: testDisk, ESPPartUUID: testESP, CachePartUUID: testCache, WindowsPartUUID: testWindows,
		ESP: "S:", Cache: "P:", Windows: "W:", BaseVersion: testBaseKey}
}

func TestBasePathIsNextToActiveChild(t *testing.T) {
	expected := `\CloudOS\Boot\base-` + testBaseKey + `.vhdx`
	if actual := exampleConfig().basePath(); actual != expected {
		t.Fatalf("base path = %q, want %q", actual, expected)
	}
}

func TestRequestRejectsUnsafeArguments(t *testing.T) {
	for name, change := range map[string]func(*Config){
		"apply without confirmation": func(config *Config) { config.Apply = true },
		"different confirmation":     func(config *Config) { config.Apply, config.ConfirmDisk = true, testESP },
		"confirmation without apply": func(config *Config) { config.ConfirmDisk = testDisk },
		"duplicate drive":            func(config *Config) { config.ESP = "p:" },
		"duplicate partition":        func(config *Config) { config.ESPPartUUID = testCache },
		"drive path":                 func(config *Config) { config.Windows = `W:\Windows` },
		"unc path":                   func(config *Config) { config.Windows = `\\server\volume` },
		"path traversal":             func(config *Config) { config.BaseVersion = `..\outside` },
		"windows device name":        func(config *Config) { config.BaseVersion = "LPT9" },
		"version extension":          func(config *Config) { config.BaseVersion = "file." },
		"alternate stream":           func(config *Config) { config.BaseVersion = "file:other" },
		"nil GUID":                   func(config *Config) { config.DiskGUID = "00000000-0000-0000-0000-000000000000" },
	} {
		t.Run(name, func(t *testing.T) {
			config := exampleConfig()
			change(&config)
			if _, err := validateConfig(config); err == nil {
				t.Fatal("accepted unsafe arguments")
			}
		})
	}
}

var testVolumes = bootVolumes{esp: volumeName{drive: "S:", device: `\Device\HarddiskVolume7`}, cache: volumeName{drive: "P:", device: `\Device\HarddiskVolume8`}, windows: volumeName{drive: "W:"}}

func bootListing(device, osdevice string) string {
	return `Windows Boot Manager
--------------------
identifier              {9dea862c-5cdd-4e70-acc1-f32b344d4795}
device                  partition=S:
path                    \EFI\Microsoft\Boot\bootmgfw.efi
description             Windows Boot Manager
default                 {` + testLoader + `}
displayorder            {` + testLoader + `}
timeout                 30

Windows Boot Loader
-------------------
identifier              {` + testLoader + `}
device                  ` + device + `
path                    \Windows\system32\winload.efi
osdevice                ` + osdevice + `
systemroot              \Windows
`
}

func TestVerifyOfflineBCDRequiresExactDefaultAndDevices(t *testing.T) {
	target := `vhd=[P:]\CloudOS\Boot\active.vhdx`
	listing := bootListing(target, `vhd=[\Device\HarddiskVolume8]\cloudos\boot\ACTIVE.VHDX`)
	compiled, err := verifyBCD(listing, testVolumes, true, false)
	if err != nil || compiled != testLoader {
		t.Fatalf("got %q, %v", compiled, err)
	}
	for name, mutated := range map[string]string{
		"parent":          bootListing(target, `vhd=[P:]\CloudOS\Boot\base-`+testBaseKey+`.vhdx`),
		"other source":    bootListing(target, `partition=W:`),
		"other vhd":       bootListing(target, `vhd=[Q:]\CloudOS\Boot\active.vhdx`),
		"locate":          bootListing(`vhd=[locate]\CloudOS\Boot\active.vhdx`, target),
		"traversal":       bootListing(`vhd=[P:]\CloudOS\Boot\..\Boot\active.vhdx`, target),
		"override":        strings.Replace(listing, "timeout", "bootsequence            {"+testLoader+"}\ntimeout", 1),
		"multiple":        strings.Replace(listing, "timeout", "                        {"+testESP+"}\ntimeout", 1),
		"wrong ESP":       strings.Replace(listing, `partition=S:`, `partition=P:`, 1),
		"wrong loader":    strings.Replace(listing, "default                 {"+testLoader, "default                 {"+testESP, 1),
		"missing":         strings.Replace(listing, "osdevice                "+`vhd=[\Device\HarddiskVolume8]\cloudos\boot\ACTIVE.VHDX`, "", 1),
		"duplicate":       strings.Replace(listing, "systemroot", "osdevice                "+target+"\nsystemroot", 1),
		"testsigned":      listing + "testsigning             Yes\n",
		"missing BOOTMGR": strings.Replace(listing, `\EFI\Microsoft\Boot\bootmgfw.efi`, `\EFI\Boot\bootx64.efi`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := verifyBCD(mutated, testVolumes, true, false); err == nil {
				t.Fatal("ambiguous or wrong BCD accepted")
			}
		})
	}
}

type mockTarget struct {
	listing      []string
	commands     []string
	installed    bool
	existing     bool
	backedUp     bool
	receipt      *Receipt
	beginErr     error
	recheckErr   error
	unstableHash bool
	hashed       int
}

func (target *mockTarget) beginApply() error     { return target.beginErr }
func (target *mockTarget) hasBCD() (bool, error) { return target.existing, nil }
func (target *mockTarget) installBootFiles(context.Context) error {
	target.installed = true
	return nil
}
func (target *mockTarget) bcdHash() (string, error) {
	target.hashed++
	if target.unstableHash && target.hashed > 1 {
		return strings.Repeat("c", 64), nil
	}
	return strings.Repeat("a", 64), nil
}
func (target *mockTarget) bootManagerHash() (string, error) { return strings.Repeat("b", 64), nil }
func (target *mockTarget) offlineBCD(_ context.Context, args ...string) (string, error) {
	target.commands = append(target.commands, strings.Join(args, " "))
	if args[0] != "/enum" {
		return "", nil
	}
	output := target.listing[0]
	target.listing = target.listing[1:]
	return output, nil
}
func (target *mockTarget) backupBCD(string) error {
	target.backedUp = true
	return nil
}
func (target *mockTarget) recheck() error { return target.recheckErr }
func (target *mockTarget) publish(_ context.Context, receipt Receipt) error {
	target.receipt = &receipt
	return nil
}

func TestRegisterReceiptRequiresPositiveReadback(t *testing.T) {
	config := exampleConfig()
	config.Apply, config.ConfirmDisk = true, testDisk
	active := `vhd=[P:]\CloudOS\Boot\active.vhdx`
	initial := bootListing(`partition=W:`, `partition=W:`)
	for name, target := range map[string]*mockTarget{
		"offline check failed": {listing: []string{initial, initial}},
		"changed BCD":          {listing: []string{initial}, unstableHash: true},
		"attachment lost":      {listing: []string{initial, bootListing(active, active)}, recheckErr: errors.New("wrong extent")},
		"apply refused":        {beginErr: errors.New("receipt exists")},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := register(context.Background(), config, testVolumes, target); err == nil || target.receipt != nil {
				t.Fatalf("receipt %v, error %v", target.receipt, err)
			}
		})
	}
	target := &mockTarget{listing: []string{initial, bootListing(active, active)}}
	receipt, err := register(context.Background(), config, testVolumes, target)
	if err != nil || receipt == nil || target.receipt == nil || !receipt.Ready || receipt.ActivePath != `\CloudOS\Boot\active.vhdx` || receipt.LoaderID != "{"+testLoader+"}" || receipt.BootSelection != "default" || !target.installed {
		t.Fatalf("missing or incomplete receipt: %+v, %v", receipt, err)
	}
	expected := []string{"/enum all /v", "/set {" + testLoader + "} device " + active, "/set {" + testLoader + "} osdevice " + active, "/enum all /v"}
	if !reflect.DeepEqual(target.commands, expected) {
		t.Fatalf("unexpected commands: %v", target.commands)
	}
}

func TestExistingStoreBackedUpBeforeUpdate(t *testing.T) {
	config := exampleConfig()
	config.Apply, config.ConfirmDisk = true, testDisk
	active := `vhd=[P:]\CloudOS\Boot\active.vhdx`
	target := &mockTarget{existing: true, listing: []string{bootListing(`partition=W:`, `partition=W:`), bootListing(active, active)}}
	_, err := register(context.Background(), config, testVolumes, target)
	if err != nil || target.installed || !target.backedUp || target.receipt == nil {
		t.Fatalf("unexpected existing-store result: %+v, %v", target, err)
	}
}

func TestRegisterMakesFreshImplicitBootManagerExplicit(t *testing.T) {
	config := exampleConfig()
	config.Apply, config.ConfirmDisk = true, testDisk
	active := `vhd=[P:]\CloudOS\Boot\active.vhdx`
	initial := strings.Replace(bootListing(`partition=W:`, `partition=W:`), "partition=S:", "boot", 1)
	target := &mockTarget{listing: []string{initial, bootListing(active, active)}}
	if _, err := register(context.Background(), config, testVolumes, target); err != nil {
		t.Fatal(err)
	}
	if target.commands[1] != "/set {"+bootmgrID+"} device partition=S:" {
		t.Fatalf("did not set the physical boot-manager ESP: %v", target.commands)
	}
}

func TestDefaultModeNeverMutates(t *testing.T) {
	target := &mockTarget{beginErr: errors.New("must not be called")}
	receipt, err := register(context.Background(), exampleConfig(), testVolumes, target)
	if err != nil || receipt != nil || target.installed || len(target.commands) != 0 {
		t.Fatalf("dry-run performed apply: %+v, %v", target, err)
	}
}
