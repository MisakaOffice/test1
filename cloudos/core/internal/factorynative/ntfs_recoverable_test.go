package factorynative

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestIsRecoverableCacheMessage(t *testing.T) {
	wrapped := fmt.Errorf("factory-native requires offline maintenance: %w", fmt.Errorf("%w: WINCACHE $LogFile: %w", ErrCacheRecoverable, errJournalVersion))
	if !IsRecoverableCacheMessage(wrapped.Error()) {
		t.Fatalf("wrapped recoverable error not recognised: %v", wrapped)
	}
	for _, message := range []string{"", "WINCACHE $LogFile: unsupported NTFS journal 2.0", "factory-native requires offline maintenance: seal does not match"} {
		if IsRecoverableCacheMessage(message) {
			t.Fatalf("classified %q as recoverable", message)
		}
	}
}

func TestVerifyNTFSWrapsRecoverableCacheErrorsOnlyForWINCACHE(t *testing.T) {
	registered := fixtureProfile(t)
	outer := ntfsIdentity{label: cacheLabel, disk: registered.disk, partition: registered.cache}
	inner := ntfsIdentity{label: "Windows"}
	for _, fixture := range []struct {
		name, flags, text string
		journal           []byte
		recoverable       bool
	}{
		{name: "dirty", flags: "0x0001 DIRTY", text: "is dirty (flags 0x0001)", recoverable: true},
		{name: "journal 2.0", flags: "0x0080", journal: journalFixture(2, 0, true), text: "unsupported NTFS journal 2.0", recoverable: true},
		{name: "needs recovery", flags: "0x0080", journal: journalFixture(1, 1, false), text: "latest NTFS transaction log restart needs recovery; fully shut down Windows", recoverable: true},
		{name: "journal 9.1", flags: "0x0080", journal: journalFixture(9, 1, true), text: "unsupported NTFS journal 9.1"},
		{name: "other flags", flags: "0x00a0", text: "unsupported NTFS flags"},
	} {
		for _, identity := range []ntfsIdentity{outer, inner} {
			t.Run(fixture.name+"/"+identity.label, func(t *testing.T) {
				journal := fixture.journal
				if journal == nil {
					journal = journalFixture(1, 1, true)
				}
				flags := fixture.flags
				if identity.label != cacheLabel && flags == "0x0080" {
					flags = "0x0000"
				}
				evidence := ntfsReader{
					probe: func() error { return nil },
					info: func() ([]byte, error) {
						return fmt.Appendf(nil, "Volume Flags: %s\nVolume Version: 3.1\n", flags), nil
					},
					list:    func() ([]byte, error) { return nil, nil },
					hiber:   func(string) ([]byte, error) { return nil, errors.New("unexpected") },
					journal: func() (journalRead, error) { return journalRead{prefix: journal, size: fixtureJournalSize}, nil },
				}
				_, err := verifyNTFS(registered, identity, evidence)
				if err == nil || !strings.Contains(err.Error(), fixture.text) {
					t.Fatalf("verifyNTFS = %v; wanted text %q", err, fixture.text)
				}
				want := fixture.recoverable && identity.label == cacheLabel
				if got := errors.Is(err, ErrCacheRecoverable); got != want {
					t.Fatalf("errors.Is(ErrCacheRecoverable) = %v; wanted %v for %v", got, want, err)
				}
				if got := IsRecoverableCacheMessage(err.Error()); got != want {
					t.Fatalf("IsRecoverableCacheMessage = %v; wanted %v for %v", got, want, err)
				}
			})
		}
	}
}

func TestValidVersionVerbIncludesRepair(t *testing.T) {
	for _, verb := range []string{"baseline-repair", "baseline-status", "baseline-boot-status", "baseline-start", "baseline-reclaim"} {
		if !ValidVersionVerb(verb) {
			t.Fatalf("%s rejected", verb)
		}
	}
	for _, verb := range []string{"repair", "baseline-repair ", "baseline-fix", ""} {
		if ValidVersionVerb(verb) {
			t.Fatalf("%q accepted", verb)
		}
	}
}

func TestRepairIntentVariableRoundTrip(t *testing.T) {
	store := &efiFixture{vars: map[string][]byte{}}
	if err := store.deleteVendor(repairIntentName, repairIntentGUID); err == nil {
		t.Fatal("deleting a missing intent must report not-exist")
	}
	if err := writeRepairIntent(store, "factory-win"); err != nil {
		t.Fatal(err)
	}
	if string(store.vars[repairIntentName+"-"+repairIntentGUID]) != "repair:factory-win\n" {
		t.Fatalf("intent payload = %q", store.vars[repairIntentName+"-"+repairIntentGUID])
	}
	if err := store.createVendor(repairIntentName, repairIntentGUID, nil); err == nil {
		t.Fatal("existing intent was overwritten")
	}
	if err := writeRepairIntent(store, "other"); err != nil || string(store.vars[repairIntentName+"-"+repairIntentGUID]) != "repair:other\n" {
		t.Fatalf("stale intent was not replaced: %v (%q)", err, store.vars[repairIntentName+"-"+repairIntentGUID])
	}
	if err := clearRepairIntent(store); err != nil || len(store.vars) != 0 {
		t.Fatalf("clearRepairIntent: %v (%v)", err, store.vars)
	}
	if err := clearRepairIntent(store); err != nil {
		t.Fatalf("clearing an absent intent must be idempotent: %v", err)
	}
}
