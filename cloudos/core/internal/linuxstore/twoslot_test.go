package linuxstore

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"clouddesktop/cloudos/core/internal/linuxbundle"
)

func seedLinuxInstance(t *testing.T, poolDir string, name string) (root *os.Root, row Row) {
	t.Helper()
	var err error
	root, err = os.OpenRoot(poolDir)
	if err != nil {
		t.Fatal(err)
	}
	baseTree := t.TempDir()
	mustWrite := func(rel, content string, mode os.FileMode) {
		full := filepath.Join(baseTree, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite("etc/os-release", "ID=debian\nVERSION_ID=13\n", 0644)
	mustWrite("etc/obsolete.conf", "remove-me-in-v1\n", 0644)
	mustWrite("opt/app/olddir/stale.txt", "stale\n", 0644)
	mustWrite("usr/local/bin/tool", "#!/bin/sh\necho v0\n", 0755)

	rootTar := filepath.Join(t.TempDir(), "v0-root.tar")
	if err := PackTarRootTree(baseTree, rootTar); err != nil {
		t.Fatal(err)
	}
	rootBytes, err := os.ReadFile(rootTar)
	if err != nil {
		t.Fatal(err)
	}
	kernelBytes := []byte("V0-KERNEL-IMAGE-" + strings.Repeat("k", 128))
	initrdBytes := []byte("V0-INITRD-IMAGE-" + strings.Repeat("i", 128))

	var bundleBuf bytes.Buffer
	inputs := []linuxbundle.Input{
		{Slot: "V0", Kind: "kernel", Size: int64(len(kernelBytes)), Reader: bytes.NewReader(kernelBytes)},
		{Slot: "V0", Kind: "initrd", Size: int64(len(initrdBytes)), Reader: bytes.NewReader(initrdBytes)},
		{Slot: "V0", Kind: "root.ext4", Size: int64(len(rootBytes)), Reader: bytes.NewReader(rootBytes)},
	}
	info, err := linuxbundle.Pack(t.Context(), &bundleBuf, linuxbundle.QCOW2, linuxbundle.Release{
		SystemID:  "debian-desktop",
		LineageID: strings.Repeat("a", 32),
		Revision:  1,
	}, inputs)
	if err != nil {
		t.Fatal(err)
	}
	src := bytes.NewReader(bundleBuf.Bytes())
	row, err = Import(t.Context(), root, "45e16bcb-3333-4111-9a11-100000000001", "45e16bcb-3333-4111-9a11-100000000002", name, src, src.Size(), info.Digest, 1<<30)
	if err != nil {
		root.Close()
		t.Fatal(err)
	}
	return root, row
}

func TestTwoSlotDraftPublishSlotSwitchAndOverlaySemantics(t *testing.T) {
	poolDir := t.TempDir()
	root, v0Row := seedLinuxInstance(t, poolDir, "Debian 教学桌面")
	defer root.Close()
	id := v0Row.InstanceID
	v0Members := append([]linuxbundle.Member{}, v0Row.Members...)

	// 1. Begin Draft, keep independent of persistent layer, test discard first.
	draftRow, err := BeginDraft(root, id)
	if err != nil || draftRow.Draft == nil || draftRow.Draft.BaseSlot != "v0" || draftRow.Draft.BaseRevision != 1 {
		t.Fatalf("BeginDraft failed: %+v err=%v", draftRow, err)
	}
	if err := ArmDraftBoot(root, id); err != nil {
		t.Fatal(err)
	}
	layers, err := InspectLayers(root, id)
	if err != nil || !layers.DraftArmed {
		t.Fatalf("expected DraftArmed: %+v err=%v", layers, err)
	}
	// Delete must refuse while draft is active.
	if err := Delete(root, id); !errors.Is(err, ErrDraftActive) {
		t.Fatalf("expected ErrDraftActive on delete, got %v", err)
	}
	// Discard draft leaves V0 and revision 1 unchanged.
	afterDiscard, err := DiscardDraft(root, id)
	if err != nil || afterDiscard.Draft != nil || afterDiscard.Revision != 1 || len(afterDiscard.Members) != 3 {
		t.Fatalf("DiscardDraft unexpected state: %+v err=%v", afterDiscard, err)
	}

	// 2. Re-open Draft, populate upper with file delete (whiteout), opaque dir replace, chmod, xattr/capability, and publish V1 (r2).
	if _, err := BeginDraft(root, id); err != nil {
		t.Fatal(err)
	}
	draftUpper := filepath.Join(poolDir, id, "draft", "upper")
	// Delete /etc/obsolete.conf via whiteout
	if err := os.MkdirAll(filepath.Join(draftUpper, "etc"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(draftUpper, "etc", ".wh.obsolete.conf"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	// Opaque replacement of /opt/app/olddir
	opaqueDir := filepath.Join(draftUpper, "opt", "app", "olddir")
	if err := os.MkdirAll(opaqueDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(opaqueDir, ".wh..wh..opq"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(opaqueDir, "fresh.txt"), []byte("only-fresh\n"), 0640); err != nil {
		t.Fatal(err)
	}
	// Updated binary with file capability xattr
	binPath := filepath.Join(draftUpper, "usr", "local", "bin", "tool")
	if err := os.MkdirAll(filepath.Dir(binPath), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(binPath, []byte("#!/bin/sh\necho v1-r2\n"), 0755); err != nil {
		t.Fatal(err)
	}
	capJSON, _ := json.Marshal(map[string]string{"security.capability": "cap_net_raw=ep"})
	if err := os.WriteFile(binPath+".cloudos-xattr", capJSON, 0600); err != nil {
		t.Fatal(err)
	}

	// Low space must refuse without altering V0 or revision.
	if _, err := PublishDraft(t.Context(), root, poolDir, id, TarRootMerger{}, 16); !errors.Is(err, ErrInsufficientSpace) {
		t.Fatalf("expected ErrInsufficientSpace, got %v", err)
	}

	v1Row, err := PublishDraft(t.Context(), root, poolDir, id, TarRootMerger{}, 1<<30)
	if err != nil {
		t.Fatalf("PublishDraft failed: %v", err)
	}
	if v1Row.Revision != 2 || v1Row.DefaultSlot != "v1" || len(v1Row.Members) != 6 || v1Row.Draft != nil {
		t.Fatalf("unexpected V1 row: %+v", v1Row)
	}
	// V0 hashes MUST be 100% immutable!
	for i := 0; i < 3; i++ {
		if v1Row.Members[i] != v0Members[i] {
			t.Fatalf("V0 member %d mutated: before=%+v after=%+v", i, v0Members[i], v1Row.Members[i])
		}
	}

	// Unpack merged V1 root and verify deletions, opaque dir, updated content, and preserved capability xattr!
	unpackedV1 := t.TempDir()
	if err := UnpackTarRootTree(filepath.Join(poolDir, id, "v1", "root.ext4"), unpackedV1); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(unpackedV1, "etc", "obsolete.conf")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("deleted file survived V1 merge")
	}
	if _, err := os.Lstat(filepath.Join(unpackedV1, "opt", "app", "olddir", "stale.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("opaque replaced file survived V1 merge")
	}
	if got, err := os.ReadFile(filepath.Join(unpackedV1, "opt", "app", "olddir", "fresh.txt")); err != nil || string(got) != "only-fresh\n" {
		t.Fatalf("missing fresh file in opaque dir: %q %v", got, err)
	}
	if got, err := os.ReadFile(filepath.Join(unpackedV1, "usr", "local", "bin", "tool")); err != nil || string(got) != "#!/bin/sh\necho v1-r2\n" {
		t.Fatalf("tool not updated: %q %v", got, err)
	}
	if pax, err := readPortableXattrs(filepath.Join(unpackedV1, "usr", "local", "bin", "tool")); err != nil || pax["SCHILY.xattr.security.capability"] != "cap_net_raw=ep" {
		t.Fatalf("capability xattr lost during V1 merge: %+v err=%v", pax, err)
	}

	// 3. Explicit rollback to V0 without deleting V1, and switch back to V1.
	onV0, err := SelectSlot(root, id, "v0")
	if err != nil || onV0.DefaultSlot != "v0" || len(onV0.Members) != 6 || onV0.Revision != 2 {
		t.Fatalf("SelectSlot v0 failed: %+v err=%v", onV0, err)
	}
	backV1, err := SelectSlot(root, id, "v1")
	if err != nil || backV1.DefaultSlot != "v1" {
		t.Fatalf("SelectSlot v1 failed: %+v err=%v", backV1, err)
	}
}

func TestPersistToRestoreSaveDiscardCancelAndConflict(t *testing.T) {
	poolDir := t.TempDir()
	root, row := seedLinuxInstance(t, poolDir, "Ubuntu 实例")
	defer root.Close()
	id := row.InstanceID

	// Switch to persist and back to restore with NO working layer -> direct switch!
	if _, err := SwitchMode(t.Context(), root, poolDir, id, "persist", "", TarRootMerger{}, 1<<30); err != nil {
		t.Fatal(err)
	}
	direct, err := SwitchMode(t.Context(), root, poolDir, id, "restore", "", TarRootMerger{}, 1<<30)
	if err != nil || direct.DefaultMode != "restore" || direct.Revision != 1 {
		t.Fatalf("direct switch failed: %+v err=%v", direct, err)
	}

	// Create persistent working layer on v0, test cancel, discard, and save (producing V1 r2).
	if _, err := SwitchMode(t.Context(), root, poolDir, id, "persist", "", TarRootMerger{}, 1<<30); err != nil {
		t.Fatal(err)
	}
	p0Upper := filepath.Join(poolDir, id, "persistent", "v0", "upper")
	if err := os.MkdirAll(filepath.Join(p0Upper, "var"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p0Upper, "var", "marker.txt"), []byte("persist-round-1"), 0644); err != nil {
		t.Fatal(err)
	}

	// Cancel keeps persist mode and working layer intact.
	cancelled, err := SwitchMode(t.Context(), root, poolDir, id, "restore", "cancel", TarRootMerger{}, 1<<30)
	if err != nil || cancelled.DefaultMode != "persist" {
		t.Fatalf("cancel altered mode: %+v err=%v", cancelled, err)
	}
	if _, err := os.Lstat(filepath.Join(p0Upper, "var", "marker.txt")); err != nil {
		t.Fatal("cancel deleted working layer")
	}

	// Discard drops working layer and switches to restore without incrementing revision.
	discarded, err := SwitchMode(t.Context(), root, poolDir, id, "restore", "discard", TarRootMerger{}, 1<<30)
	if err != nil || discarded.DefaultMode != "restore" || discarded.Revision != 1 || len(discarded.Members) != 3 {
		t.Fatalf("discard failed: %+v err=%v", discarded, err)
	}
	if _, err := os.Lstat(p0Upper); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("discard left persistent layer behind")
	}

	// Recreate persistent working layer on v0 and SAVE -> publishes V1 r2!
	if _, err := SwitchMode(t.Context(), root, poolDir, id, "persist", "", TarRootMerger{}, 1<<30); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(p0Upper, "var"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p0Upper, "var", "saved.txt"), []byte("saved-into-v1"), 0644); err != nil {
		t.Fatal(err)
	}
	saved, err := SwitchMode(t.Context(), root, poolDir, id, "restore", "save", TarRootMerger{}, 1<<30)
	if err != nil || saved.DefaultMode != "restore" || saved.DefaultSlot != "v1" || saved.Revision != 2 || len(saved.Members) != 6 {
		t.Fatalf("save to V1 failed: %+v err=%v", saved, err)
	}

	// Lineage conflict test: select V0 while V1 r2 exists, create persistent layer on V0, try to save -> MUST REFUSE and preserve working layer!
	if _, err := SelectSlot(root, id, "v0"); err != nil {
		t.Fatal(err)
	}
	if _, err := SwitchMode(t.Context(), root, poolDir, id, "persist", "", TarRootMerger{}, 1<<30); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(p0Upper, "etc"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p0Upper, "etc", "diverged.conf"), []byte("from-v0"), 0644); err != nil {
		t.Fatal(err)
	}
	layers, err := InspectLayers(root, id)
	if err != nil || !layers.ConflictWithV1 {
		t.Fatalf("expected ConflictWithV1=true, got %+v err=%v", layers, err)
	}
	if _, err := SwitchMode(t.Context(), root, poolDir, id, "restore", "save", TarRootMerger{}, 1<<30); !errors.Is(err, ErrLineageConflict) {
		t.Fatalf("expected ErrLineageConflict, got %v", err)
	}
	if _, err := os.Lstat(filepath.Join(p0Upper, "etc", "diverged.conf")); err != nil {
		t.Fatal("conflict refusal destroyed working layer")
	}
}

func TestAtomicKernelSwitchAndCrashRecovery(t *testing.T) {
	poolDir := t.TempDir()
	root, row := seedLinuxInstance(t, poolDir, "Debian 内核升级测试")
	defer root.Close()
	id := row.InstanceID

	// 1. Kernel modified without matching initrd MUST be refused!
	if _, err := BeginDraft(root, id); err != nil {
		t.Fatal(err)
	}
	draftUpper := filepath.Join(poolDir, id, "draft", "upper")
	if err := os.MkdirAll(filepath.Join(draftUpper, "boot"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(draftUpper, "boot", "vmlinuz-6.12.99"), []byte("new-kernel-only"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := PublishDraft(t.Context(), root, poolDir, id, TarRootMerger{}, 1<<30); !errors.Is(err, ErrAtomicBootMismatch) {
		t.Fatalf("expected ErrAtomicBootMismatch for kernel-only change, got %v", err)
	}

	// 2. Provide complete atomic pair (.cloudos-boot-update/{kernel,initrd}) -> succeeds!
	bootStage := filepath.Join(draftUpper, ".cloudos-boot-update")
	if err := os.MkdirAll(bootStage, 0700); err != nil {
		t.Fatal(err)
	}
	newK := []byte("NEW-V1-KERNEL-6.12.99-" + strings.Repeat("K", 128))
	newI := []byte("NEW-V1-INITRD-6.12.99-" + strings.Repeat("I", 128))
	if err := os.WriteFile(filepath.Join(bootStage, "kernel"), newK, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bootStage, "initrd"), newI, 0600); err != nil {
		t.Fatal(err)
	}

	// Simulate crash right after backing up old V1 (before receipt commit) -> Recover rolls back cleanly and keeps draft!
	PublishFaultHook = func(step string) error {
		if step == "after-backup-old-v1" {
			return errors.New("simulated power loss before commit")
		}
		return nil
	}
	if _, err := PublishDraft(t.Context(), root, poolDir, id, TarRootMerger{}, 1<<30); err == nil {
		PublishFaultHook = nil
		t.Fatal("expected simulated crash")
	}
	PublishFaultHook = nil
	if _, err := Rename(root, id, "blocked"); !errors.Is(err, ErrPendingTx) {
		t.Fatalf("expected ErrPendingTx while unrecovered, got %v", err)
	}
	if err := Recover(t.Context(), root); err != nil {
		t.Fatalf("Recover after uncommitted crash failed: %v", err)
	}
	recovered, err := Get(root, id)
	if err != nil || recovered.Revision != 1 || len(recovered.Members) != 3 || recovered.Draft == nil {
		t.Fatalf("unexpected state after rollback recovery: %+v err=%v", recovered, err)
	}

	// Simulate crash AFTER receipt commit -> Recover finishes cleanup and preserves committed V1 r2!
	PublishFaultHook = func(step string) error {
		if step == "after-receipt-commit" {
			return errors.New("simulated power loss after receipt commit")
		}
		return nil
	}
	_, _ = PublishDraft(t.Context(), root, poolDir, id, TarRootMerger{}, 1<<30)
	PublishFaultHook = nil
	if err := Recover(t.Context(), root); err != nil {
		t.Fatalf("Recover after committed crash failed: %v", err)
	}
	committed, err := Get(root, id)
	if err != nil || committed.Revision != 2 || len(committed.Members) != 6 || committed.Draft != nil || committed.HasPendingTx {
		t.Fatalf("unexpected state after forward recovery: %+v err=%v", committed, err)
	}
	if committed.Members[3].Size != int64(len(newK)) || committed.Members[4].Size != int64(len(newI)) {
		t.Fatalf("V1 kernel/initrd not atomically updated: %+v", committed.Members[3:5])
	}

	// Rename & Delete isolation (with another sibling instance + simulated delete interruption)
	siblingRoot, sibling := seedLinuxInstance(t, poolDir, "Sibling Ubuntu")
	defer siblingRoot.Close()
	renamed, err := Rename(root, id, "已改名的 Debian")
	if err != nil || renamed.Name != "已改名的 Debian" || renamed.BundleSHA256 != committed.BundleSHA256 {
		t.Fatalf("Rename altered digest or failed: %+v err=%v", renamed, err)
	}
	DeleteFaultHook = func(step string) error {
		return errors.New("simulated crash mid-delete")
	}
	if err := Delete(root, id); err == nil {
		DeleteFaultHook = nil
		t.Fatal("expected mid-delete fault")
	}
	DeleteFaultHook = nil
	if err := Recover(t.Context(), root); err != nil {
		t.Fatal(err)
	}
	remaining, err := List(root)
	if err != nil || len(remaining) != 1 || remaining[0].InstanceID != sibling.InstanceID {
		t.Fatalf("expected only sibling to survive delete+recover, got %+v err=%v", remaining, err)
	}
}
