package factorynative

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"clouddesktop/cloudos/core/internal/cachelayout"
	"clouddesktop/cloudos/core/internal/imagebundle"
)

func TestDistributionSystemsProtectionMatchesFactorySeal(t *testing.T) {
	_, err := factoryDirectoryDigest("/cache", instanceDirectoryDescriptor(), func(path string) ([]byte, error) {
		if path == "/cache/"+cachelayout.Systems {
			if !bytes.Equal(distributionDirectoryDescriptor(path), instanceDirectoryDescriptor()) {
				t.Fatal("Systems must use the private managed directory descriptor")
			}
		} else if !bytes.Equal(distributionDirectoryDescriptor(path), firstInstallDescriptor()) {
			t.Fatalf("unexpected Windows protection on %s", path)
		}
		return distributionDirectoryDescriptor(path), nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestDistributionRenameUsesPinnedDirectories(t *testing.T) {
	point := t.TempDir()
	stage := filepath.Join(point, cachelayout.Transfer, strings.Repeat("a", 64))
	factory := filepath.Join(point, cachelayout.Factory)
	for _, path := range []string{stage, factory} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	scratch, err := os.OpenRoot(stage)
	if err != nil {
		t.Fatal(err)
	}
	defer scratch.Close()
	boot, err := os.OpenRoot(factory)
	if err != nil {
		t.Fatal(err)
	}
	defer boot.Close()
	if err := scratch.WriteFile(imagebundle.V1Filename, []byte("received"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(factory, factory+".pinned"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(factory, 0700); err != nil {
		t.Fatal(err)
	}
	if err := renameDistributionFile(scratch, imagebundle.V1Filename, boot, "version-2.vhdx"); err != nil {
		t.Fatal(err)
	}
	if err := renameDistributionFile(boot, "version-2.vhdx", scratch, imagebundle.V1Filename); err != nil {
		t.Fatal(err)
	}
	if data, err := scratch.ReadFile(imagebundle.V1Filename); err != nil || string(data) != "received" {
		t.Fatalf("rollback lost candidate: %q, %v", data, err)
	}
	if entries, err := os.ReadDir(factory); err != nil || len(entries) != 0 {
		t.Fatalf("replacement directory was used: %v, %v", entries, err)
	}
}

func TestFirstInstallPolicyBindsTargetAndTrustedAssetDigests(t *testing.T) {
	registered := fixtureProfile(t)
	document := blankPolicyDocument{SchemaVersion: 1, SystemID: registered.systemID, Name: registered.name,
		MachineUUID: registered.machine.String(), DiskGUID: registered.disk.String(), ESPPartUUID: registered.esp.String(), CachePartUUID: registered.cache.String(),
		TemplateDiskGUID: registered.disk.String(), TemplateESP: registered.esp.String(), TemplateCache: registered.cache.String(),
		BootManagerSHA256: strings.Repeat("a", 64), BCDTemplateSHA256: strings.Repeat("b", 64)}
	data, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	policy, err := parseBlankDistributionPolicy(data)
	if err != nil || policy.target.disk != registered.disk || policy.target.machine != registered.machine || policy.bcdHash != document.BCDTemplateSHA256 {
		t.Fatalf("invalid provisioned policy: %+v, %v", policy, err)
	}
	for _, invalid := range [][]byte{
		[]byte(strings.Replace(string(data), `"schemaVersion":1`, `"schemaVersion":1,"schemaVersion":1`, 1)),
		[]byte(strings.Replace(string(data), document.BootManagerSHA256, "unverified", 1)),
		[]byte(strings.Replace(string(data), document.CachePartUUID, document.ESPPartUUID, 1)),
	} {
		if _, err := parseBlankDistributionPolicy(invalid); err == nil {
			t.Fatalf("accepted invalid policy: %s", invalid)
		}
	}
}

func TestFirstInstallBootOptionTargetsOnlyVerifiedESP(t *testing.T) {
	registered := fixtureProfile(t)
	esp := partition{number: 1, first: 2048, count: 1024, id: registered.esp}
	option := windowsBootOption(esp)
	if !matchesWindowsOption(option, esp) {
		t.Fatal("Windows Boot Manager option did not round-trip")
	}
	esp.id = registered.cache
	if matchesWindowsOption(option, esp) {
		t.Fatal("Windows Boot Manager option also matched a different partition")
	}
	if err := checkWindowsReadOnly(firstInstallDescriptor()); err != nil {
		t.Fatalf("new immutable paths have an invalid NTFS DACL: %v", err)
	}
}

func TestDistributionDiscardRefusesForeignAndMultiLinkFiles(t *testing.T) {
	parent := t.TempDir()
	protected := filepath.Join(parent, activeName)
	if err := os.WriteFile(protected, []byte("protected"), 0600); err != nil {
		t.Fatal(err)
	}
	scratch := filepath.Join(parent, "scratch")
	if err := os.Mkdir(scratch, 0700); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(scratch)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	manifest := imagebundle.Manifest{V1: &imagebundle.Member{Size: 4 * mib}}
	check := func(string) error { return nil }
	if err := root.WriteFile(distributionJournal, []byte("journal"), 0600); err != nil {
		t.Fatal(err)
	}
	candidate := filepath.Join(scratch, imagebundle.V1Filename)
	if err := os.Link(protected, candidate); err != nil {
		t.Fatal(err)
	}
	if err := discardDistributionFiles(t.Context(), root, manifest, false, check); err == nil {
		t.Fatal("discard accepted a hard link to active.vhdx")
	}
	if _, err := root.Lstat(distributionJournal); err != nil {
		t.Fatalf("discard changed the journal before verifying all paths: %v", err)
	}
	if err := os.Remove(candidate); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile(activeName, []byte("foreign"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := discardDistributionFiles(t.Context(), root, manifest, false, check); err == nil {
		t.Fatal("discard accepted a foreign entry")
	}
	if err := root.Remove(activeName); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile(imagebundle.V1Filename, []byte("partly received"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := discardDistributionFiles(t.Context(), root, manifest, false, check); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{imagebundle.V1Filename, distributionJournal} {
		if _, err := root.Lstat(name); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected %s to be discarded: %v", name, err)
		}
	}
	if data, err := os.ReadFile(protected); err != nil || string(data) != "protected" {
		t.Fatalf("discard modified protected data: %q, %v", data, err)
	}
}

func TestPromotedIdentityIgnoresMountDeviceButNotReplacementOrAliases(t *testing.T) {
	path := filepath.Join(t.TempDir(), "staged.vhdx")
	if err := os.WriteFile(path, []byte("staged bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	stat := *before.Sys().(*syscall.Stat_t)
	stat.Dev++
	remounted := distributionTestInfo{FileInfo: before, stat: stat}
	if !sameDistributionCandidateAcrossMounts(before, remounted) {
		t.Fatal("remount changed only the Linux device number")
	}
	remounted.stat.Ino++
	if sameDistributionCandidateAcrossMounts(before, remounted) {
		t.Fatal("an unrelated inode could be moved to scratch")
	}
	remounted.stat.Ino--
	remounted.stat.Nlink++
	if sameDistributionCandidateAcrossMounts(before, remounted) {
		t.Fatal("a multi-linked inode could be moved to scratch")
	}
}

type distributionTestInfo struct {
	os.FileInfo
	stat syscall.Stat_t
}

func (info distributionTestInfo) Sys() any { return &info.stat }
