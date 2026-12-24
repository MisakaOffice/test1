package linuxstore

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"

	"clouddesktop/cloudos/core/internal/linuxbundle"
)

const txFileName = "tx.json"

var (
	ErrPendingTx         = errors.New("Linux instance has an unfinished transaction; recover it first")
	ErrLineageConflict   = errors.New("Linux 还原点或修订历史不匹配，已阻止覆盖")
	ErrInsufficientSpace = errors.New("insufficient pool space for Linux V1 publication")
	ErrDraftActive       = errors.New("Linux instance has an active update draft; publish or discard it first")
	ErrNoWorkingLayer    = errors.New("no modified working layer to publish")
)

type LayerState struct {
	LineageID          string `json:"lineageId,omitempty"`
	V0SHA256           string `json:"v0Sha256,omitempty"`
	ContentSHA256      string `json:"contentSha256,omitempty"`
	InstanceID         string `json:"instanceId"`
	DefaultSlot        string `json:"defaultSlot"`
	DefaultMode        string `json:"defaultMode"`
	HasV1              bool   `json:"hasV1"`
	CurrentRevision    uint64 `json:"currentRevision"`
	NextRevision       uint64 `json:"nextRevision"`
	HasPersistentLayer bool   `json:"hasPersistentLayer"`
	PersistentSlot     string `json:"persistentSlot,omitempty"`
	ConflictWithV1     bool   `json:"conflictWithV1"`
	ConflictReason     string `json:"conflictReason,omitempty"`
	Draft              *Draft `json:"draft,omitempty"`
	DraftArmed         bool   `json:"draftArmed"`
}

type pendingTx struct {
	Kind         string   `json:"kind"`
	InstanceID   string   `json:"instanceId"`
	StageDir     string   `json:"stageDir,omitempty"`
	ConsumePath  string   `json:"consumePath,omitempty"`
	TargetDigest string   `json:"targetDigest,omitempty"`
	NextReceipt  *receipt `json:"nextReceipt,omitempty"`
}

func loadReceipt(root *os.Root, id string) (receipt, error) {
	if !validID(id) {
		return receipt{}, errors.New("invalid Linux instance ID")
	}
	name := path.Join(id, "instance.json")
	stat, err := root.Lstat(name)
	if err != nil {
		return receipt{}, err
	}
	if !stat.Mode().IsRegular() || stat.Size() > maxReceiptSize {
		return receipt{}, errors.New("invalid instance receipt")
	}
	file, err := root.Open(name)
	if err != nil {
		return receipt{}, err
	}
	defer file.Close()
	var entry receipt
	dec := json.NewDecoder(io.LimitReader(file, maxReceiptSize))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&entry); err != nil {
		return receipt{}, err
	}
	if dec.Decode(new(any)) != io.EOF {
		return receipt{}, errors.New("trailing receipt data")
	}
	// Validate via Get
	if _, err := Get(root, id); err != nil {
		return receipt{}, err
	}
	return entry, nil
}

func requireNoPendingTx(root *os.Root, id string) error {
	if _, err := root.Lstat(path.Join(id, txFileName)); err == nil {
		return ErrPendingTx
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if _, err := root.Lstat(".deleting-" + id); err == nil {
		return ErrPendingTx
	}
	return nil
}

func writeReceiptAtomic(root *os.Root, id string, entry receipt) error {
	digest, err := linuxbundle.ManifestDigest(entry.Manifest)
	if err != nil {
		return err
	}
	entry.Digest = hex.EncodeToString(digest[:])
	body, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	tmp := path.Join(id, ".instance.json.tmp")
	_ = root.Remove(tmp)
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(body)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		_ = root.Remove(tmp)
		return err
	}
	if err := root.Rename(tmp, path.Join(id, "instance.json")); err != nil {
		_ = root.Remove(tmp)
		return err
	}
	return syncDirectory(root, id)
}

func writeTx(root *os.Root, dir string, tx pendingTx) error {
	body, err := json.Marshal(tx)
	if err != nil {
		return err
	}
	tmp := path.Join(tx.StageDir, ".tx.tmp")
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer root.Remove(tmp)
	_, err = f.Write(body)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err := root.Link(tmp, path.Join(dir, txFileName)); err != nil {
		return err
	}
	return syncDirectory(root, dir)
}

func Rename(root *os.Root, id, newName string) (Row, error) {
	if !validName(newName) {
		return Row{}, errors.New("invalid Linux system name")
	}
	if err := requireNoPendingTx(root, id); err != nil {
		return Row{}, err
	}
	entry, err := loadReceipt(root, id)
	if err != nil {
		return Row{}, err
	}
	entry.Name = newName
	if err := writeReceiptAtomic(root, id, entry); err != nil {
		return Row{}, err
	}
	return Get(root, id)
}

func SelectSlot(root *os.Root, id, slot string) (Row, error) {
	if slot != "v0" && slot != "v1" {
		return Row{}, errors.New("slot must be v0 or v1")
	}
	if err := requireNoPendingTx(root, id); err != nil {
		return Row{}, err
	}
	entry, err := loadReceipt(root, id)
	if err != nil {
		return Row{}, err
	}
	if entry.Draft != nil {
		return Row{}, ErrDraftActive
	}
	if slot == "v1" && len(entry.Manifest.Members) != 6 {
		return Row{}, errors.New("instance has no published V1 slot")
	}
	entry.DefaultSlot = slot
	if err := writeReceiptAtomic(root, id, entry); err != nil {
		return Row{}, err
	}
	return Get(root, id)
}

func SetDataDisk(root *os.Root, id, dataDiskID string) (Row, error) {
	if dataDiskID != "" && !validID(dataDiskID) {
		return Row{}, errors.New("invalid Linux data disk ID")
	}
	if err := requireNoPendingTx(root, id); err != nil {
		return Row{}, err
	}
	entry, err := loadReceipt(root, id)
	if err != nil {
		return Row{}, err
	}
	entry.DataDiskID = dataDiskID
	if err := writeReceiptAtomic(root, id, entry); err != nil {
		return Row{}, err
	}
	return Get(root, id)
}

func dirHasEntries(root *os.Root, rel string) bool {
	f, err := root.Open(rel)
	if err != nil {
		return false
	}
	defer f.Close()
	items, err := f.ReadDir(2)
	return err == nil && len(items) > 0
}

func layerSummary(row Row) LayerState {
	state := LayerState{
		InstanceID:      row.InstanceID,
		DefaultSlot:     row.DefaultSlot,
		DefaultMode:     row.DefaultMode,
		HasV1:           len(row.Members) == 6,
		CurrentRevision: row.Revision,
		NextRevision:    row.Revision + 1,
		Draft:           row.Draft,
	}
	if len(row.Members) != 3 && !state.HasV1 {
		return state
	}
	digest := func(members []linuxbundle.Member) string {
		hasher := sha256.New()
		fmt.Fprintf(hasher, "cloudos-linux-members-v1\x00%s\x00", row.SystemID)
		for _, member := range members {
			fmt.Fprintf(hasher, "%s\x00%s\x00%d\x00%s\x00", member.Slot, member.Kind, member.Size, member.SHA256)
		}
		return hex.EncodeToString(hasher.Sum(nil))
	}
	state.LineageID = row.LineageID
	state.V0SHA256 = digest(row.Members[:3])
	if row.DefaultSlot == "v0" {
		state.ContentSHA256 = state.V0SHA256
	} else if row.DefaultSlot == "v1" && state.HasV1 {
		state.ContentSHA256 = digest(row.Members[3:])
	}
	return state
}

func InspectLayers(root *os.Root, id string) (LayerState, error) {
	row, err := Get(root, id)
	if err != nil {
		return LayerState{}, err
	}
	state := layerSummary(row)
	hasV1 := state.HasV1
	if _, err := root.Lstat(path.Join(id, "draft", "armed")); err == nil {
		state.DraftArmed = true
	}
	// Check active slot first, then fallback to the other slot if it left an unmerged persistent layer.
	candidates := []string{row.DefaultSlot}
	if row.DefaultSlot == "v1" {
		candidates = []string{"v0", "v1"}
	} else if hasV1 {
		candidates = []string{"v0", "v1"}
	}
	for _, slot := range candidates {
		if dirHasEntries(root, path.Join(id, "persistent", slot, "upper")) {
			state.HasPersistentLayer = true
			state.PersistentSlot = slot
			if slot == "v0" && hasV1 {
				state.ConflictWithV1 = true
				state.ConflictReason = fmt.Sprintf("当前工作层基于 V0，但实例已存在更高版本 V1 (r%d)；禁止静默覆盖已发布的 V1。", row.Revision)
			}
			break
		}
	}
	return state, nil
}

func BeginDraft(root *os.Root, id string) (Row, error) {
	if err := requireNoPendingTx(root, id); err != nil {
		return Row{}, err
	}
	entry, err := loadReceipt(root, id)
	if err != nil {
		return Row{}, err
	}
	if entry.Draft == nil {
		latestSlot := "v0"
		if len(entry.Manifest.Members) == 6 {
			latestSlot = "v1"
		}
		entry.Draft = &Draft{
			BaseSlot:     latestSlot,
			BaseRevision: entry.Manifest.Release.Revision,
			BaseDigest:   entry.Digest,
		}
	}
	for _, dir := range []string{
		path.Join(id, "draft"),
		path.Join(id, "draft", "upper"),
		path.Join(id, "draft", "work"),
	} {
		if err := root.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return Row{}, err
		}
	}
	if err := writeReceiptAtomic(root, id, entry); err != nil {
		return Row{}, err
	}
	return Get(root, id)
}

// ArmDraftBoot marks that the next persist boot for this instance targets draft/{upper,work}
// rather than persistent/<slot>/{upper,work}, keeping draft and persist working layers strictly separate.
func ArmDraftBoot(root *os.Root, id string) error {
	row, err := Get(root, id)
	if err != nil {
		return err
	}
	if row.Draft == nil {
		return errors.New("no active update draft to arm")
	}
	armedPath := path.Join(id, "draft", "armed")
	_ = root.Remove(armedPath)
	f, err := root.OpenFile(armedPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(row.Draft.BaseSlot + "\n")
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close(), syncDirectory(root, path.Join(id, "draft")))
}

func DiscardDraft(root *os.Root, id string) (Row, error) {
	if err := requireNoPendingTx(root, id); err != nil {
		return Row{}, err
	}
	entry, err := loadReceipt(root, id)
	if err != nil {
		return Row{}, err
	}
	if entry.Draft == nil {
		return entry.row(), nil
	}
	if err := root.RemoveAll(path.Join(id, "draft")); err != nil {
		return Row{}, err
	}
	entry.Draft = nil
	if err := writeReceiptAtomic(root, id, entry); err != nil {
		return Row{}, err
	}
	return Get(root, id)
}

func PublishDraft(ctx context.Context, root *os.Root, poolDir, id string, merger RootMerger, available int64) (Row, error) {
	if err := requireNoPendingTx(root, id); err != nil {
		return Row{}, err
	}
	entry, err := loadReceipt(root, id)
	if err != nil {
		return Row{}, err
	}
	if entry.Draft == nil {
		return Row{}, errors.New("instance has no active update draft")
	}
	latestSlot := "v0"
	if len(entry.Manifest.Members) == 6 {
		latestSlot = "v1"
	}
	if entry.Draft.BaseSlot != latestSlot || entry.Draft.BaseRevision != entry.Manifest.Release.Revision || entry.Draft.BaseDigest != entry.Digest {
		return Row{}, ErrLineageConflict
	}
	upperRel := path.Join(id, "draft", "upper")
	if !dirHasEntries(root, upperRel) {
		return Row{}, ErrNoWorkingLayer
	}
	return publishMergedV1(ctx, root, poolDir, id, entry, entry.Draft.BaseSlot, path.Join(id, "draft"), upperRel, merger, available, true)
}

// SwitchMode handles switching between restore and persist modes, including the 3-way prompt
// ("save", "discard", "cancel") when returning from persist to restore with an active working layer.
func SwitchMode(ctx context.Context, root *os.Root, poolDir, id, targetMode, action string, merger RootMerger, available int64) (Row, error) {
	if targetMode != "restore" && targetMode != "persist" {
		return Row{}, errors.New("mode must be restore or persist")
	}
	if err := requireNoPendingTx(root, id); err != nil {
		return Row{}, err
	}
	entry, err := loadReceipt(root, id)
	if err != nil {
		return Row{}, err
	}
	if targetMode == "persist" {
		entry.DefaultMode = "persist"
		if err := writeReceiptAtomic(root, id, entry); err != nil {
			return Row{}, err
		}
		return Get(root, id)
	}
	// Switching to restore:
	if action == "cancel" {
		return Get(root, id)
	}
	layers, err := InspectLayers(root, id)
	if err != nil {
		return Row{}, err
	}
	if !layers.HasPersistentLayer {
		entry.DefaultMode = "restore"
		if err := writeReceiptAtomic(root, id, entry); err != nil {
			return Row{}, err
		}
		return Get(root, id)
	}
	switch action {
	case "discard":
		if err := root.RemoveAll(path.Join(id, "persistent", layers.PersistentSlot)); err != nil {
			return Row{}, err
		}
		entry.DefaultMode = "restore"
		if err := writeReceiptAtomic(root, id, entry); err != nil {
			return Row{}, err
		}
		return Get(root, id)
	case "save":
		if layers.ConflictWithV1 {
			return Row{}, ErrLineageConflict
		}
		consumeRel := path.Join(id, "persistent", layers.PersistentSlot)
		upperRel := path.Join(consumeRel, "upper")
		return publishMergedV1(ctx, root, poolDir, id, entry, layers.PersistentSlot, consumeRel, upperRel, merger, available, false)
	default:
		return Row{}, errors.New("persistent working layer exists; choose save, discard or cancel")
	}
}

func verifySlotIntegrity(ctx context.Context, root *os.Root, id, slot string, members []linuxbundle.Member) error {
	offset := 0
	if slot == "v1" {
		if len(members) != 6 {
			return errors.New("missing V1 members in manifest")
		}
		offset = 3
	}
	for i := 0; i < 3; i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		expected := members[offset+i]
		rel := path.Join(id, slot, expected.Kind)
		f, err := root.Open(rel)
		if err != nil {
			return err
		}
		info, statErr := f.Stat()
		if statErr != nil || !info.Mode().IsRegular() || info.Size() != expected.Size {
			f.Close()
			return fmt.Errorf("slot %s %s size mismatch", slot, expected.Kind)
		}
		h := sha256.New()
		_, copyErr := io.Copy(h, f)
		f.Close()
		if copyErr != nil || hex.EncodeToString(h.Sum(nil)) != expected.SHA256 {
			return fmt.Errorf("slot %s %s digest mismatch", slot, expected.Kind)
		}
	}
	return nil
}

func measureStagedMember(root *os.Root, slotLabel, kind, rel string) (linuxbundle.Member, error) {
	f, err := root.Open(rel)
	if err != nil {
		return linuxbundle.Member{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 {
		return linuxbundle.Member{}, fmt.Errorf("invalid staged %s", kind)
	}
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil || n != info.Size() {
		return linuxbundle.Member{}, fmt.Errorf("hash staged %s: %w", kind, err)
	}
	return linuxbundle.Member{
		Slot:   slotLabel,
		Kind:   kind,
		Size:   info.Size(),
		Stored: info.Size(),
		Codec:  "none",
		SHA256: hex.EncodeToString(h.Sum(nil)),
	}, nil
}

// publishMergedV1 stages a full cumulative V1 (kernel, initrd, root.ext4), verifies V0 immutability,
// journals the swap in tx.json for crash recovery, commits the incremented revision, and cleans up.
var PublishFaultHook func(step string) error

func publishMergedV1(ctx context.Context, root *os.Root, poolDir, id string, entry receipt, baseSlot, consumeRel, upperRel string, merger RootMerger, available int64, clearDraft bool) (Row, error) {
	if err := ctx.Err(); err != nil {
		return Row{}, err
	}
	if merger == nil {
		merger = DefaultMerger()
	}
	// Verify V0 is completely untouched before starting.
	if err := verifySlotIntegrity(ctx, root, id, "v0", entry.Manifest.Members); err != nil {
		return Row{}, fmt.Errorf("V0 integrity check failed: %w", err)
	}
	if baseSlot == "v1" {
		if err := verifySlotIntegrity(ctx, root, id, "v1", entry.Manifest.Members); err != nil {
			return Row{}, fmt.Errorf("V1 base integrity check failed: %w", err)
		}
	}
	baseOffset := 0
	if baseSlot == "v1" {
		baseOffset = 3
	}
	var requiredBytes int64
	for i := 0; i < 3; i++ {
		requiredBytes += entry.Manifest.Members[baseOffset+i].Size
	}
	if available < requiredBytes {
		return Row{}, ErrInsufficientSpace
	}

	var nonceBytes [8]byte
	if _, err := rand.Read(nonceBytes[:]); err != nil {
		return Row{}, err
	}
	stageRel := fmt.Sprintf(".publish-%s-%x", id, nonceBytes)
	stageV1Rel := path.Join(stageRel, "v1")
	if err := root.Mkdir(stageRel, 0700); err != nil {
		return Row{}, err
	}
	if err := root.Mkdir(stageV1Rel, 0700); err != nil {
		_ = root.RemoveAll(stageRel)
		return Row{}, err
	}
	defer root.RemoveAll(stageRel)

	hostPath := func(rel string) string {
		return filepath.Join(poolDir, filepath.FromSlash(rel))
	}
	in := MergeInput{
		BaseKernelPath: hostPath(path.Join(id, baseSlot, "kernel")),
		BaseInitrdPath: hostPath(path.Join(id, baseSlot, "initrd")),
		BaseRootPath:   hostPath(path.Join(id, baseSlot, "root.ext4")),
		UpperDir:       hostPath(upperRel),
		OutKernelPath:  hostPath(path.Join(stageV1Rel, "kernel")),
		OutInitrdPath:  hostPath(path.Join(stageV1Rel, "initrd")),
		OutRootPath:    hostPath(path.Join(stageV1Rel, "root.ext4")),
	}
	if err := merger.Merge(ctx, in); err != nil {
		return Row{}, err
	}

	var v1Members []linuxbundle.Member
	var actualBytes int64
	for _, kind := range []string{"kernel", "initrd", "root.ext4"} {
		m, err := measureStagedMember(root, "V1", kind, path.Join(stageV1Rel, kind))
		if err != nil {
			return Row{}, err
		}
		actualBytes += m.Size
		v1Members = append(v1Members, m)
	}
	if available < actualBytes {
		return Row{}, ErrInsufficientSpace
	}
	next := entry
	next.Source = nil
	next.Manifest.Release = linuxbundle.Release{
		SystemID:     entry.Manifest.Release.SystemID,
		LineageID:    entry.Manifest.Release.LineageID,
		Revision:     entry.Manifest.Release.Revision + 1,
		ParentSHA256: entry.Digest,
	}
	next.Manifest.Members = append([]linuxbundle.Member{}, entry.Manifest.Members[:3]...)
	next.Manifest.Members = append(next.Manifest.Members, v1Members...)
	if err := linuxbundle.CheckSuccessor(entry.Manifest, next.Manifest); err != nil {
		return Row{}, err
	}
	nextDigest, err := linuxbundle.ManifestDigest(next.Manifest)
	if err != nil {
		return Row{}, err
	}
	next.Digest = hex.EncodeToString(nextDigest[:])
	next.DefaultSlot = "v1"
	next.DefaultMode = "restore"
	if clearDraft {
		next.Draft = nil
	}

	return commitV1(ctx, root, nil, entry, next, stageRel, consumeRel)
}

// Delete removes only files owned exclusively by this Linux instance under /cloudos-linux/<id>.
// It refuses when a draft or unrecovered transaction exists, and never deletes bound personal data disks.
var DeleteFaultHook func(step string) error

func Delete(root *os.Root, id string) error {
	if !validID(id) {
		return errors.New("invalid Linux instance ID")
	}
	if err := requireNoPendingTx(root, id); err != nil {
		return err
	}
	entry, err := loadReceipt(root, id)
	if err != nil {
		return err
	}
	if entry.Draft != nil {
		return ErrDraftActive
	}
	tombstone := ".deleting-" + id
	if err := root.Rename(id, tombstone); err != nil {
		return err
	}
	if err := syncDirectory(root, "."); err != nil {
		return err
	}
	if DeleteFaultHook != nil {
		if err := DeleteFaultHook("after-rename-tombstone"); err != nil {
			return err
		}
	}
	if err := root.RemoveAll(tombstone); err != nil {
		return err
	}
	return syncDirectory(root, ".")
}

// Recover reconciles interrupted publish-v1 or delete transactions conservatively:
// uncommitted V1 publishes roll back to the intact prior slot without losing the working layer;
// committed V1 publishes finish cleanup; committed tombstone deletes finish removing the tombstone.
func Recover(ctx context.Context, root *os.Root) error {
	return RecoverWithCache(ctx, root, nil)
}
