package fastboot

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func ledgerFixture() Transaction {
	return Transaction{
		ID:             strings.Repeat("1", 32),
		InstanceID:     strings.Repeat("2", 32),
		PoolID:         strings.Repeat("3", 32),
		Token:          strings.Repeat("a", 32),
		ManifestSHA256: strings.Repeat("b", 64),
		Phase:          Preparing,
	}
}

func requireLedger(test *testing.T, dir string, want Transaction) {
	test.Helper()
	got, err := Read(dir)
	if err != nil || got != want {
		test.Fatalf("want unchanged transaction in %s, got phase %s, error %v", want.Phase, got.Phase, err)
	}
}

func TestLedgerTransitions(test *testing.T) {
	for _, path := range [][]Phase{
		{Preparing, Ready, Consumed, Reconciling, Done},
		{Preparing, Ready, Cancelled},
		{Preparing, Hold},
		{Preparing, Ready, Hold},
		{Preparing, Ready, Consumed, Hold},
		{Preparing, Ready, Consumed, Reconciling, Hold},
	} {
		test.Run(fmt.Sprint(path), func(test *testing.T) {
			dir := test.TempDir()
			tx := ledgerFixture()
			if got, err := Read(dir); err == nil || got != (Transaction{}) {
				test.Fatal("empty ledger returned a transaction")
			}
			if err := Advance(dir, tx.ID, Preparing, Ready); err == nil {
				test.Fatal("advance on empty ledger")
			}
			if err := Start(dir, tx); err != nil {
				test.Fatal(err)
			}
			requireLedger(test, dir, tx)
			for _, next := range path[1:] {
				if Advance(dir, tx.PoolID, tx.Phase, next) == nil {
					test.Fatal("accepted another transaction ID")
				}
				if err := Advance(dir, tx.ID, tx.Phase, next); err != nil {
					test.Fatal(err)
				}
				if Advance(dir, tx.ID, tx.Phase, next) == nil {
					test.Fatal("replayed a transition")
				}
				tx.Phase = next
				requireLedger(test, dir, tx)
			}
			if Start(dir, ledgerFixture()) == nil {
				test.Fatal("reused a terminal ledger")
			}
			for _, next := range []Phase{Preparing, Ready, Cancelled, Consumed, Reconciling, Done, Hold, "unknown"} {
				if Advance(dir, tx.ID, tx.Phase, next) == nil {
					test.Fatalf("escaped %s to %s", tx.Phase, next)
				}
			}
			requireLedger(test, dir, tx)
		})
	}
}

func TestLedgerRejectsInvalidStart(test *testing.T) {
	dir := test.TempDir()
	for _, invalid := range []string{"", strings.Repeat("a", 31), strings.Repeat("a", 33), strings.Repeat("0", 32), strings.Repeat("A", 32), strings.Repeat("z", 32)} {
		tx := ledgerFixture()
		for _, field := range []*string{&tx.ID, &tx.InstanceID, &tx.PoolID, &tx.Token} {
			original := *field
			*field = invalid
			if Start(dir, tx) == nil {
				test.Fatal("accepted malformed identity or token")
			}
			*field = original
		}
	}
	for _, digest := range []string{"", strings.Repeat("a", 63), strings.Repeat("a", 65), strings.Repeat("x", 64), strings.Repeat("A", 64), strings.Repeat("0", 64)} {
		tx := ledgerFixture()
		tx.ManifestSHA256 = digest
		if Start(dir, tx) == nil {
			test.Fatal("accepted malformed digest")
		}
	}
	for _, phase := range []Phase{"", Ready, Cancelled, Consumed, Reconciling, Done, Hold, "unknown"} {
		tx := ledgerFixture()
		tx.Phase = phase
		if Start(dir, tx) == nil {
			test.Fatalf("started in %q", phase)
		}
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		test.Fatalf("invalid start modified directory: %v, %v", entries, err)
	}
}

func TestLedgerRejectsSkippedPhases(test *testing.T) {
	dir := test.TempDir()
	tx := ledgerFixture()
	if err := Start(dir, tx); err != nil {
		test.Fatal(err)
	}
	for _, step := range []struct {
		reject []Phase
		next   Phase
	}{
		{[]Phase{Preparing, Cancelled, Consumed, Reconciling, Done, ""}, Ready},
		{[]Phase{Preparing, Ready, Reconciling, Done, "unknown"}, Consumed},
		{[]Phase{Preparing, Ready, Cancelled, Consumed, Done}, Reconciling},
		{[]Phase{Preparing, Ready, Cancelled, Consumed, Reconciling}, Done},
	} {
		for _, invalid := range step.reject {
			if Advance(dir, tx.ID, tx.Phase, invalid) == nil {
				test.Fatalf("accepted %s -> %s", tx.Phase, invalid)
			}
		}
		requireLedger(test, dir, tx)
		if err := Advance(dir, tx.ID, tx.Phase, step.next); err != nil {
			test.Fatal(err)
		}
		tx.Phase = step.next
	}
}

func TestLedgerRequiresIsolatedDirectory(test *testing.T) {
	dir := test.TempDir()
	foreign := filepath.Join(dir, "pending-win-boot.json")
	if err := os.WriteFile(foreign, []byte("existing"), 0600); err != nil {
		test.Fatal(err)
	}
	for _, path := range []string{dir, foreign, filepath.Join(dir, "missing")} {
		if Start(path, ledgerFixture()) == nil {
			test.Fatalf("started in %q", path)
		}
	}
	if data, err := os.ReadFile(foreign); err != nil || string(data) != "existing" {
		test.Fatalf("foreign file changed: %v", err)
	}
}

func readyLedger(test *testing.T) (string, Transaction) {
	test.Helper()
	dir := test.TempDir()
	tx := ledgerFixture()
	if err := Start(dir, tx); err != nil {
		test.Fatal(err)
	}
	if err := Advance(dir, tx.ID, Preparing, Ready); err != nil {
		test.Fatal(err)
	}
	tx.Phase = Ready
	return dir, tx
}

func requireLedgerBlocked(test *testing.T, dir string) {
	test.Helper()
	tx := ledgerFixture()
	if got, err := Read(dir); err == nil || got != (Transaction{}) {
		test.Fatalf("ambiguous history returned phase %q: %v", got.Phase, err)
	}
	if Start(dir, tx) == nil || Advance(dir, tx.ID, Ready, Consumed) == nil {
		test.Fatal("wrote through an ambiguous ledger")
	}
	if _, err := Read(dir); err == nil {
		test.Fatal("ledger reset on retry")
	}
}

func TestLedgerInterruptedAppend(test *testing.T) {
	for _, filename := range []string{"03.intent", "03.commit", "pending-win-boot.json"} {
		test.Run(filename, func(test *testing.T) {
			dir, tx := readyLedger(test)
			tx.Phase = Consumed
			path := filepath.Join(dir, filename)
			data := []byte(recordBytes(3, tx))
			if err := os.WriteFile(path, data, 0600); err != nil {
				test.Fatal(err)
			}
			requireLedgerBlocked(test, dir)
			if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, data) {
				test.Fatalf("overwrote interrupted append: %v", err)
			}
		})
	}
}

func TestLedgerPublishCannotReplaceCommit(test *testing.T) {
	dir, tx := readyLedger(test)
	root, err := os.OpenRoot(dir)
	if err != nil {
		test.Fatal(err)
	}
	defer root.Close()
	if err := root.WriteFile("03.commit", []byte("already published"), 0600); err != nil {
		test.Fatal(err)
	}
	tx.Phase = Consumed
	if appendRecord(root, 3, tx) == nil {
		test.Fatal("published over existing commit")
	}
	if got, err := root.ReadFile("03.commit"); err != nil || string(got) != "already published" {
		test.Fatalf("changed existing commit: %v", err)
	}
	requireLedgerBlocked(test, dir)
}

func TestLedgerRejectsDamagedOrigin(test *testing.T) {
	for _, fault := range []string{"checksum", "version", "token", "digest", "phase"} {
		test.Run(fault, func(test *testing.T) {
			dir := test.TempDir()
			tx := ledgerFixture()
			if err := Start(dir, tx); err != nil {
				test.Fatal(err)
			}
			switch fault {
			case "token":
				tx.Token = strings.Repeat("0", 32)
			case "digest":
				tx.ManifestSHA256 = strings.Repeat("g", 64)
			case "phase":
				tx.Phase = Ready
			}
			data := recordBytes(1, tx)
			switch fault {
			case "checksum":
				data = strings.Replace(data, tx.Token, strings.Repeat("f", 32), 1)
			case "version":
				data = strings.Replace(data, "P3v1", "P3v2", 1)
			}
			if err := os.WriteFile(filepath.Join(dir, "01.intent"), []byte(data), 0600); err != nil {
				test.Fatal(err)
			}
			requireLedgerBlocked(test, dir)
		})
	}
}

func TestLedgerRejectsAmbiguousHistory(test *testing.T) {
	for _, fault := range []string{"torn", "bit flip", "trailing", "oversized", "changed token", "skipped phase", "wrong step", "missing origin", "copied commit", "noncanonical name", "directory"} {
		test.Run(fault, func(test *testing.T) {
			dir, tx := readyLedger(test)
			path := filepath.Join(dir, "02.commit")
			data, err := os.ReadFile(path)
			if err != nil {
				test.Fatal(err)
			}
			switch fault {
			case "torn":
				data = data[:len(data)-1]
			case "bit flip":
				data = bytes.Replace(data, []byte(tx.Token), []byte(strings.Repeat("d", 32)), 1)
			case "trailing":
				data = append(data, data...)
			case "oversized":
				data = bytes.Repeat([]byte("x"), 4096)
			case "changed token":
				tx.Token = strings.Repeat("c", 32)
				data = []byte(recordBytes(2, tx))
			case "skipped phase":
				tx.Phase = Consumed
				data = []byte(recordBytes(2, tx))
			case "wrong step":
				data = []byte(recordBytes(3, tx))
			case "missing origin":
				for _, name := range []string{"01.intent", "01.commit"} {
					if err := os.Remove(filepath.Join(dir, name)); err != nil {
						test.Fatal(err)
					}
				}
				data = nil
			case "copied commit", "directory":
				if err := os.Remove(path); err != nil {
					test.Fatal(err)
				}
				if fault == "directory" {
					if err := os.Mkdir(path, 0700); err != nil {
						test.Fatal(err)
					}
					data = nil
				}
			case "noncanonical name":
				if err := os.Rename(path, filepath.Join(dir, "02.COMMIT")); err != nil {
					test.Fatal(err)
				}
				data = nil
			}
			if data != nil {
				if err := os.WriteFile(path, data, 0600); err != nil {
					test.Fatal(err)
				}
			}
			requireLedgerBlocked(test, dir)
		})
	}
}

func TestLedgerConcurrentWriters(test *testing.T) {
	dir := test.TempDir()
	race := func(write func(int) error) int {
		test.Helper()
		const writers = 16
		gate := make(chan struct{})
		results := make(chan int, writers)
		for index := range writers {
			go func() {
				<-gate
				if write(index) != nil {
					results <- -1
					return
				}
				results <- index
			}()
		}
		close(gate)
		winner, successes := -1, 0
		for range writers {
			if index := <-results; index >= 0 {
				winner = index
				successes++
			}
		}
		if successes != 1 {
			test.Fatalf("expected exactly one winner, got %d", successes)
		}
		return winner
	}
	proposal := func(index int) Transaction {
		tx := ledgerFixture()
		tx.ID = fmt.Sprintf("%032x", index+1)
		return tx
	}
	winner := race(func(index int) error { return Start(dir, proposal(index)) })
	tx := proposal(winner)
	requireLedger(test, dir, tx)
	race(func(int) error { return Advance(dir, tx.ID, Preparing, Ready) })
	choices := []Phase{Consumed, Cancelled}
	winner = race(func(index int) error { return Advance(dir, tx.ID, Ready, choices[index%2]) })
	tx.Phase = choices[winner%2]
	requireLedger(test, dir, tx)
}
