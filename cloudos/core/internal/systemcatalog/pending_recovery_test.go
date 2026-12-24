package systemcatalog

import (
	"bytes"
	"errors"
	"os"
	"testing"
)

func TestRecoverPendingChecksOperationUnderVerifiedPoolLock(t *testing.T) {
	catalog := separateCatalog(t)
	id, _, trash := pendingPoolDelete(t, catalog, true)
	before := signedCatalogBytes(t, catalog)
	expected := Operation{Kind: "delete", InstanceID: id}
	for _, stale := range []Operation{{Kind: "enroll", InstanceID: id}, {Kind: "delete", InstanceID: newID()}} {
		if err := catalog.RecoverPending(stale); err == nil {
			t.Fatalf("stale confirmation accepted: %+v", stale)
		}
	}
	unverified := catalog
	unverified.BackingDir += "-offline"
	if err := unverified.RecoverPending(expected); !errors.Is(err, ErrOwnership) {
		t.Fatalf("unverified pool accepted: %v", err)
	}
	if !bytes.Equal(before, signedCatalogBytes(t, catalog)) {
		t.Fatal("mismatched recovery changed the pending transaction")
	}
	if err := catalog.RecoverPending(expected); err != nil {
		t.Fatal(err)
	}
	if view, err := catalog.List(); err != nil || view.PendingOperation != nil || len(view.Systems) != 0 {
		t.Fatalf("exact pending delete not recovered: %+v, %v", view, err)
	}
	if _, err := os.Stat(trash); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("quarantine was not removed: %v", err)
	}
	if err := catalog.RecoverPending(expected); err == nil {
		t.Fatal("completed transaction was accepted as pending")
	}
}
