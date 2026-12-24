package fastboot

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

func TestProbeBoundToOfflineStore(t *testing.T) {
	input := ProbeInput{InstanceID: strings.Repeat("1", 32), PoolID: strings.Repeat("a", 32), ESP: strings.Repeat("2", 32), BCD: []byte("regf-test"), Manager: []byte("MZ-test")}
	first, err := PrepareProbe(t.TempDir(), input)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	second, err := PrepareProbe(dir, input)
	if err != nil || len(first) != 136 || bytes.Equal(first, second) {
		t.Fatalf("expected distinct fixed-size probe permits: %v", err)
	}
	bcd := sha256.Sum256(input.BCD)
	manager := sha256.Sum256(input.Manager)
	if string(second[:8]) != "CLOUDQA1" || !bytes.Equal(second[72:104], bcd[:]) || !bytes.Equal(second[104:], manager[:]) {
		t.Fatal("wrong manifest layout")
	}
	tx, err := Read(dir)
	digest := sha256.Sum256(second)
	if err != nil || tx.Phase != Ready || tx.ID != hex.EncodeToString(second[8:24]) || tx.ManifestSHA256 != hex.EncodeToString(digest[:]) {
		t.Fatalf("unbound transaction: %+v %v", tx, err)
	}
	if _, err := PrepareProbe(dir, input); err == nil {
		t.Fatal("second permit in one transaction directory")
	}
	for _, invalid := range []string{"", strings.Repeat("0", 32), strings.Repeat("A", 32), "../other", input.PoolID} {
		input.InstanceID = invalid
		if _, err := PrepareProbe(t.TempDir(), input); err == nil {
			t.Fatalf("accepted %q", invalid)
		}
	}
}

func TestProbeReconcileRequiresIndependentTicket(t *testing.T) {
	input := ProbeInput{InstanceID: strings.Repeat("1", 32), PoolID: strings.Repeat("a", 32), ESP: strings.Repeat("2", 32), BCD: []byte("regf-test"), Manager: []byte("MZ-test")}
	for _, state := range []byte{0, 1, 2, 3, 4} {
		dir := t.TempDir()
		permit, err := PrepareProbe(dir, input)
		if err != nil {
			t.Fatal(err)
		}
		digest := sha256.Sum256(permit)
		ticket := append([]byte{state}, digest[:]...)
		if state == 4 {
			ticket[0], ticket[1] = 2, ticket[1]^1
		}
		err = RecordProbeResult(dir, ticket)
		row, readErr := Read(dir)
		want := map[byte]Phase{0: Hold, 1: Hold, 2: Consumed, 3: Cancelled, 4: Hold}[state]
		if readErr != nil || row.Phase != want || (err != nil) != (want == Hold) {
			t.Fatalf("result %d: %v %v %s", state, err, readErr, row.Phase)
		}
		if RecordProbeResult(dir, ticket) == nil {
			t.Fatal("accepted duplicate consumption")
		}
	}
}
