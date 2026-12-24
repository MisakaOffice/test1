package baseline

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"testing"

	"clouddesktop/cloudos/core/internal/imagerelease"
)

const testReleaseSystem = "win10-ltsc"

func hexDigest(digest [32]byte) string { return hex.EncodeToString(digest[:]) }

func TestReleaseAndImportFollowLineageNotFileDigest(t *testing.T) {
	reference, _ := testEngine(t)
	reference.systemID = testReleaseSystem
	stageRelease(t, reference, 1)
	history := load(t, reference).ReleaseHistory()
	lineage := artifact("base").ContentDigest
	compacted := [32]byte{7, 7}
	tx, err := reference.PrepareCompactBase(lineage, compacted)
	if err != nil {
		t.Fatal(err)
	}
	if err := reference.Commit(tx, compactEvidence("compact-base", compacted)); err != nil {
		t.Fatal(err)
	}
	request := ImportRequest{BaseDigest: lineage, ImageDigest: [32]byte{3, 2}, Default: V1}
	if _, err := reference.PlanImport(request); err != nil {
		t.Fatalf("import against lineage rejected after compaction: %v", err)
	}
	wrong := request
	wrong.BaseDigest = compacted
	if _, err := reference.PlanImport(wrong); err == nil {
		t.Fatal("import matched the compacted file digest instead of the lineage")
	}
	peer := &Engine{store: &memoryStore{}, binding: Binding{"installation", "seal"}, key: [32]byte{1}}
	peerBase := artifact("compact-base")
	peerBase.ContentDigest = compacted
	if err := peer.InitializeWithLineage(peerBase, artifact("blank-0"), "legacy", lineage); err != nil {
		t.Fatal(err)
	}
	stageRelease(t, peer, 1)
	peer.systemID = testReleaseSystem
	if err := peer.RegisterRelease(testReleaseSystem, compacted, [32]byte{3, 1}, &history); err == nil {
		t.Fatal("registration matched the file digest instead of the lineage")
	}
	if err := peer.RegisterRelease(testReleaseSystem, lineage, [32]byte{3, 1}, &history); err != nil {
		t.Fatal(err)
	}
	if !load(t, peer).ReleaseHistory().Equal(history) {
		t.Fatal("peer did not adopt the reference history")
	}
	fresh := &Engine{store: &memoryStore{}, binding: Binding{"installation", "seal"}, key: [32]byte{1}, systemID: testReleaseSystem}
	if err := fresh.InitializeWithLineage(peerBase, artifact("blank-0"), "legacy", lineage); err != nil {
		t.Fatal(err)
	}
	stageRelease(t, fresh, 1)
	if head, _ := load(t, fresh).ReleaseHistory().Latest(); head.V0Digest != hexDigest(lineage) {
		t.Fatalf("first publish used file digest %s as V0 identity", head.V0Digest)
	}
}

func TestReleaseRevisionIsIndependentOfBootAndLocalGeneration(t *testing.T) {
	engine, _ := testEngine(t)
	engine.systemID = testReleaseSystem
	apply(t, engine, StartUpdate, Evidence{ActiveFileID: "draft-failed", RetiredFileID: "legacy"})
	tx := prepare(t, engine, Publish)
	if err := engine.Commit(tx, Evidence{}); !errors.Is(err, ErrPending) {
		t.Fatalf("bad publish evidence accepted: %v", err)
	}
	if err := engine.Abort(tx, func(Catalog, Transaction) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if _, known := load(t, engine).ReleaseHistory().Latest(); known {
		t.Fatal("failed publication claimed a revision")
	}
	apply(t, engine, Discard, Evidence{RetiredFileID: "draft-failed"})
	for index := byte(1); index <= 3; index++ {
		stageRelease(t, engine, index)
		catalog := load(t, engine)
		head, ok := catalog.ReleaseHistory().Latest()
		if !ok || head.Revision != uint64(index) || catalog.Published != VersionID(index)+1 {
			t.Fatalf("publish %d: physical %d, release %+v", index, catalog.Published, head)
		}
	}
	before := load(t, engine).ReleaseHistory()
	apply(t, engine, RollbackPrevious, Evidence{})
	apply(t, engine, Normal, Evidence{ActiveFileID: "booted-v0"})
	after := load(t, engine)
	if !before.Equal(after.ReleaseHistory()) || after.LatestSlot() != V0 {
		t.Fatal("booting V0 changed the replication head")
	}
	for _, version := range after.ReclaimableVersions() {
		if err := engine.ConfirmVersionReclaimed(load(t, engine).Revision, version); err != nil {
			t.Fatal(err)
		}
	}
	if !before.Equal(load(t, engine).ReleaseHistory()) {
		t.Fatal("reclaiming detached files lost ancestry")
	}
}

func TestImportCommitsSourceHistoryAfterReopen(t *testing.T) {
	source, _ := testEngine(t)
	source.systemID = testReleaseSystem
	for index := byte(1); index <= 3; index++ {
		stageRelease(t, source, index)
	}
	history := load(t, source).ReleaseHistory()
	target, store := testEngine(t)
	target.systemID = testReleaseSystem
	request := ImportRequest{BaseDigest: artifact("base").ContentDigest, ImageDigest: [32]byte{3, 3}, Default: V0, Release: &history}
	wrong := request
	wrong.ImageDigest[0]++
	if _, err := target.PrepareImport(wrong); err == nil {
		t.Fatal("accepted history for a different payload")
	}
	tx, err := target.PrepareImport(request)
	if err != nil {
		t.Fatal(err)
	}
	reopened := &Engine{store: store, binding: target.binding, key: target.key, systemID: testReleaseSystem}
	if pending := load(t, reopened); pending.Pending == nil || *pending.Pending != tx || pending.Release != nil {
		t.Fatal("staging import made source history visible early")
	}
	evidence := Evidence{ActiveFileID: "legacy", Image: artifact("imported"), Template: artifact("imported-template")}
	evidence.Image.ContentDigest = request.ImageDigest
	if err := reopened.Commit(tx, evidence); err != nil {
		t.Fatal(err)
	}
	catalog := load(t, reopened)
	if catalog.Published != 1 || catalog.LatestSlot() != V0 || !catalog.ReleaseHistory().Equal(history) {
		t.Fatalf("import replaced source identity: %+v", catalog.ReleaseHistory())
	}
	stageRelease(t, reopened, 4)
	if comparison := imagerelease.Compare(history, load(t, reopened).ReleaseHistory()); comparison.Relation != imagerelease.Behind || comparison.Distance != 1 {
		t.Fatalf("local publish did not extend imported ancestry: %+v", comparison)
	}
}

func TestAbortImportDoesNotRetainIncomingHistory(t *testing.T) {
	engine, _ := testEngine(t)
	engine.systemID = testReleaseSystem
	stageRelease(t, engine, 1)
	before := load(t, engine).ReleaseHistory()
	head, _ := before.Latest()
	next, err := before.Append(head.V1Digest)
	if err != nil {
		t.Fatal(err)
	}
	request := ImportRequest{BaseDigest: artifact("base").ContentDigest, ImageDigest: [32]byte{3, 1}, Default: V1, Release: &next}
	tx, err := engine.PrepareImport(request)
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.Abort(tx, func(Catalog, Transaction) error { return nil }); err != nil {
		t.Fatal(err)
	}
	after := load(t, engine)
	if after.PendingRelease != nil || !after.ReleaseHistory().Equal(before) {
		t.Fatal("abort changed the published history or left metadata pending")
	}
}

func TestLegacyReleaseRegistrationRequiresBothVerifiedDigests(t *testing.T) {
	reference, store := testEngine(t)
	stageRelease(t, reference, 1)
	if bytes.Contains(store.data, []byte(`"release"`)) || len(load(t, reference).ReleaseHistory().Records) != 0 {
		t.Fatal("old catalog promoted itself")
	}
	reference.systemID = testReleaseSystem
	base, image := artifact("base").ContentDigest, [32]byte{3, 1}
	if err := reference.RegisterRelease(testReleaseSystem, base, image, nil); err != nil {
		t.Fatal(err)
	}
	history := load(t, reference).ReleaseHistory()
	peer, _ := testEngine(t)
	stageRelease(t, peer, 1)
	for _, digests := range [][2][32]byte{{{9}, image}, {base, {9}}} {
		if err := peer.RegisterRelease(testReleaseSystem, digests[0], digests[1], &history); err == nil {
			t.Fatal("claimed reference identity with differing bytes")
		}
	}
	if err := peer.RegisterRelease(testReleaseSystem, base, image, &history); err != nil {
		t.Fatal(err)
	}
	if err := peer.RegisterRelease("another-system", base, image, &history); err == nil {
		t.Fatal("idempotent registration bypassed system validation")
	}
	claimed := load(t, peer)
	head, ok := claimed.ReleaseHistory().Latest()
	if !ok || head.Revision != 1 || !claimed.ReleaseHistory().Equal(history) {
		t.Fatalf("peer did not claim only source r1: %+v", head)
	}
	request := ImportRequest{BaseDigest: base, ImageDigest: image, Default: V0}
	tx, err := peer.PrepareImport(request)
	if err != nil {
		t.Fatal(err)
	}
	imported := artifact("old-usb-image")
	imported.ContentDigest = image
	if err := peer.Commit(tx, Evidence{Image: imported, Template: artifact("old-usb-template")}); err != nil {
		t.Fatal(err)
	}
	if _, known := load(t, peer).ReleaseHistory().Latest(); known {
		t.Fatal("legacy USB import inferred release identity from bytes")
	}
}

func stageRelease(t *testing.T, engine *Engine, index byte) {
	t.Helper()
	suffix := fmt.Sprint(index)
	draft := "draft-" + suffix
	var retired string
	if active := load(t, engine).Active; active != nil {
		retired = active.FileID
	}
	apply(t, engine, StartUpdate, Evidence{ActiveFileID: draft, RetiredFileID: retired})
	image := artifact("image-" + suffix)
	image.ContentDigest = [32]byte{3, index}
	apply(t, engine, Publish, Evidence{DraftFileID: draft, RetiredFileID: draft, Image: image, Template: artifact("template-" + suffix)})
}
