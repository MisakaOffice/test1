package linuxstore

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"clouddesktop/cloudos/core/internal/imagerelease"
	"clouddesktop/cloudos/core/internal/linuxbundle"
)

func testWireDigest(t *testing.T, manifest linuxbundle.Manifest, slot string) string {
	t.Helper()
	revision := manifest.Release.Revision
	members := manifest.Members[:3]
	if slot == "V1" {
		members = manifest.Members[3:]
	} else {
		revision = 1
	}
	header, err := json.Marshal(struct {
		Slot      string               `json:"slot"`
		SystemID  string               `json:"systemID"`
		LineageID string               `json:"lineageID"`
		Revision  uint64               `json:"revision"`
		Members   []linuxbundle.Member `json:"members"`
	}{slot, manifest.Release.SystemID, manifest.Release.LineageID, revision, members})
	if err != nil {
		t.Fatal(err)
	}
	data := make([]byte, 4096)
	copy(data, "CLDLNXSL")
	binary.BigEndian.PutUint32(data[8:], uint32(len(header)))
	copy(data[12:], header)
	for _, member := range members {
		data = append(data, slot+member.Kind...)
		if slot == "V1" {
			data = append(data, '0'+byte(revision))
		}
	}
	data = append(data, make([]byte, -len(data)&511)...)
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

func TestLANHistorySkipRevision(t *testing.T) {
	for _, split := range []bool{false, true} {
		root, cache := incrementalPool(t, split)
		row, base := importIncrementalBase(t, root, cache, 1)
		id := row.InstanceID
		v0 := testWireDigest(t, base.Manifest, "V0")
		first, err := LANHistory(root, id, v0, "")
		if err != nil || first.Match("linux-debian-desktop", v0, v0) != nil {
			t.Fatalf("V0 history: %+v %v", first, err)
		}
		_, second := incrementalBundle(t, 2, base.HexDigest())
		middle, err := first.Append(testWireDigest(t, second.Manifest, "V1"))
		if err != nil {
			t.Fatal(err)
		}
		source, update := incrementalBundle(t, 3, base.HexDigest())
		v1 := testWireDigest(t, update.Manifest, "V1")
		target, err := middle.Append(v1)
		if err != nil {
			t.Fatal(err)
		}
		apply := func(history imagerelease.History) error {
			_, err := ApplyIncrementalWithHistory(t.Context(), root, root.Name(), id, source, source.Size(), update.Digest, 1<<20, cache, history)
			return err
		}
		wrongHead, _ := middle.Append(strings.Repeat("b", 64))
		fork, _ := imagerelease.New("linux-debian-desktop", strings.Repeat("b", 64), row.LineageID, v0)
		fork, _ = fork.Append(middle.Records[1].V1Digest)
		fork, _ = fork.Append(v1)
		invalid := target.Clone()
		invalid.Records[1].ParentID = strings.Repeat("b", 64)
		for _, history := range []imagerelease.History{wrongHead, fork, invalid, middle, {}} {
			if err := apply(history); !errors.Is(err, ErrLineageConflict) {
				t.Fatalf("unproven history accepted: %+v %v", history, err)
			}
		}
		crash := errors.New("power loss")
		for _, point := range []string{"after-install-v1", "after-receipt-commit"} {
			PublishFaultHook = func(step string) error {
				if step == point {
					return crash
				}
				return nil
			}
			err := apply(target)
			PublishFaultHook = nil
			if !errors.Is(err, crash) {
				t.Fatalf("r1 to r3 did not reach %s: %v", point, err)
			}
			if err := RecoverWithCache(t.Context(), root, cache); err != nil {
				t.Fatal(err)
			}
		}
		reopened, err := os.OpenRoot(root.Name())
		if err != nil {
			t.Fatal(err)
		}
		got, err := LANHistory(reopened, id, v0, v1)
		reopened.Close()
		if err != nil || !got.Equal(target) {
			t.Fatalf("recovered history: %+v %v", got, err)
		}
		full, info := incrementalBundle(t, 3, middle.Records[1].ID)
		copyRow, err := ImportWithHistory(t.Context(), root, root.Name(), row.PoolPARTUUID, row.FSUUID, "copy", full, full.Size(), info.Digest, 1<<20, cache, target)
		if err != nil {
			t.Fatal(err)
		}
		got, err = LANHistory(root, copyRow.InstanceID, v0, v1)
		if err != nil || !got.Equal(target) {
			t.Fatalf("full import history: %+v %v", got, err)
		}
	}
}

func TestLegacyLANAnchors(t *testing.T) {
	root, cache := incrementalPool(t, true)
	row, base := importIncrementalBase(t, root, cache, 1)
	legacy, err := loadReceipt(root, row.InstanceID)
	if err != nil {
		t.Fatal(err)
	}
	legacy.Manifest.Release.Revision = 2
	legacy.Manifest.Release.ParentSHA256 = strings.Repeat("e", 64)
	if err := writeReceiptAtomic(root, row.InstanceID, legacy); err != nil {
		t.Fatal(err)
	}
	row, err = Get(root, row.InstanceID)
	if err != nil {
		t.Fatal(err)
	}
	v0 := testWireDigest(t, base.Manifest, "V0")
	if _, err := LANHistory(root, row.InstanceID, v0, ""); err != nil {
		t.Fatalf("legacy V0 r2 blocked: %v", err)
	}
	source, update := incrementalBundle(t, 3, row.BundleSHA256)
	old, err := ImportWithCache(t.Context(), root, root.Name(), row.PoolPARTUUID, row.FSUUID, "old", source, source.Size(), update.Digest, 1<<20, cache)
	if err != nil {
		t.Fatal(err)
	}
	v1 := testWireDigest(t, update.Manifest, "V1")
	anchor, err := LANHistory(root, old.InstanceID, v0, v1)
	if err != nil || anchor.Match("linux-debian-desktop", v0, v1) != nil || len(anchor.Records) != 3 {
		t.Fatalf("legacy V1 r3 blocked: %+v %v", anchor, err)
	}
	if anchor.Records[1].V1Digest == v1 || anchor.Records[1].V1Digest == v0 {
		t.Fatal("missing V1 history repeats a real slot digest")
	}
	if _, err := ApplyIncrementalWithHistory(t.Context(), root, root.Name(), row.InstanceID, source, source.Size(), update.Digest, 1<<20, cache, anchor); err != nil {
		t.Fatalf("V0 r2 to anchored r3: %v", err)
	}
	got, err := LANHistory(root, row.InstanceID, v0, v1)
	if err != nil || !got.Equal(anchor) {
		t.Fatalf("receipt retry mismatch: %+v %v", got, err)
	}
	full, info := incrementalBundle(t, 3, anchor.Records[1].ID)
	clone, err := ImportWithHistory(t.Context(), root, root.Name(), row.PoolPARTUUID, row.FSUUID, "clone", full, full.Size(), info.Digest, 1<<20, cache, anchor)
	if err != nil {
		t.Fatal(err)
	}
	got, err = LANHistory(root, clone.InstanceID, v0, v1)
	if err != nil || !got.Equal(anchor) {
		t.Fatalf("full import lost anchor: %+v %v", got, err)
	}
	fourth, next := incrementalBundle(t, 4, old.BundleSHA256)
	v4 := testWireDigest(t, next.Manifest, "V1")
	branch, _ := imagerelease.New("linux-debian-desktop", v0, old.LineageID, v0)
	for _, digest := range []string{strings.Repeat("f", 64), v1, v4} {
		branch, err = branch.Append(digest)
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ApplyIncrementalWithHistory(t.Context(), root, root.Name(), old.InstanceID, fourth, fourth.Size(), next.Digest, 1<<20, cache, branch); !errors.Is(err, ErrLineageConflict) {
		t.Fatalf("legacy anchor matched undocumented history: %v", err)
	}
	if _, err := ApplyIncrementalWithCache(t.Context(), root, root.Name(), old.InstanceID, fourth, fourth.Size(), next.Digest, 1<<20, cache); err != nil {
		t.Fatal(err)
	}
	got, err = LANHistory(root, old.InstanceID, v0, v4)
	if err != nil || imagerelease.Compare(anchor, got).Relation != imagerelease.Behind {
		t.Fatalf("new revision lost legacy anchor: %+v %v", got, err)
	}
}

func TestLegacyV0RevisionDoesNotBlockFirstV1(t *testing.T) {
	for _, revision := range []uint64{1, 2} {
		root, cache := incrementalPool(t, false)
		base, info := testBundleSlots(t, 2, strings.Repeat("a", 64), false)
		row, err := Import(t.Context(), root, "45e16bcb-3333-4111-9a11-100000000001", "45e16bcb-3333-4111-9a11-100000000002", "legacy", base, base.Size(), info.Digest, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		parent := row.BundleSHA256
		if revision == 1 {
			parent = ""
		}
		source, incoming := testBundleSlots(t, revision, parent, true)
		v0 := testWireDigest(t, info.Manifest, "V0")
		v1 := testWireDigest(t, incoming.Manifest, "V1")
		history, err := imagerelease.New("linux-debian-desktop", v0, row.LineageID, v1)
		if revision == 2 {
			history, err = history.Append(v1)
		}
		if err != nil {
			t.Fatal(err)
		}
		updated, err := ApplyIncrementalWithHistory(t.Context(), root, root.Name(), row.InstanceID, source, source.Size(), incoming.Digest, 1<<20, cache, history)
		if err != nil || updated.Revision != revision || len(updated.Members) != 6 {
			t.Fatalf("first V1 r%d: %+v %v", revision, updated, err)
		}
	}
}

func TestLegacyDraftPublishRetainsFirstKnownV1(t *testing.T) {
	root, row := seedLinuxInstance(t, t.TempDir(), "legacy")
	defer root.Close()
	id := row.InstanceID
	entry, err := loadReceipt(root, id)
	if err != nil {
		t.Fatal(err)
	}
	entry.Manifest.Release.Revision = 2
	entry.Manifest.Release.ParentSHA256 = strings.Repeat("a", 64)
	if err := writeReceiptAtomic(root, id, entry); err != nil {
		t.Fatal(err)
	}
	v0, err := wireDigest(t.Context(), root, nil, id, entry, "V0")
	if err != nil {
		t.Fatal(err)
	}
	var anchor imagerelease.History
	for _, revision := range []uint64{3, 4} {
		if _, err := BeginDraft(root, id); err != nil {
			t.Fatal(err)
		}
		if err := root.WriteFile(id+"/draft/upper/version", []byte{byte(revision)}, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := PublishDraft(t.Context(), root, root.Name(), id, TarRootMerger{}, 1<<20); err != nil {
			t.Fatal(err)
		}
		published, err := loadReceipt(root, id)
		if err != nil {
			t.Fatal(err)
		}
		v1, err := wireDigest(t.Context(), root, nil, id, published, "V1")
		if err != nil {
			t.Fatal(err)
		}
		history, err := LANHistory(root, id, v0, v1)
		if err != nil || uint64(len(history.Records)) != revision {
			t.Fatalf("legacy draft r%d: %+v %v", revision, history, err)
		}
		if revision == 3 {
			anchor = history
		} else if imagerelease.Compare(anchor, history).Relation != imagerelease.Behind {
			t.Fatal("published successor lost the old V1 anchor")
		}
	}
}
