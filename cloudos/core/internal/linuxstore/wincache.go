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
	"strings"

	"clouddesktop/cloudos/core/internal/cachelayout"
	"clouddesktop/cloudos/core/internal/imagerelease"
	"clouddesktop/cloudos/core/internal/linuxbundle"
)

// CachePool describes the external WINCACHE (NTFS) directory storing multi-GiB Linux ext4
// root and working-layer loop images while P3 retains small boot assets (kernel, initrd, receipt).
type CachePool struct {
	Root        *os.Root
	Transfer    *os.Root
	Dir         string
	PARTUUID    string
	Available   int64
	PrepareSlot func(ctx context.Context, kernelPath, initrdPath, rootExt4Path string) error
	LayerDriver WorkingLayerDriver
}

type WorkingLayerDriver interface {
	EnsureLayer(ctx context.Context, cacheRoot *os.Root, cacheDir, relBase string, virtualBytes int64) error
	HasUpperChanges(ctx context.Context, cacheRoot *os.Root, cacheDir, relBase string) (bool, error)
	WithMountedUpper(ctx context.Context, cacheRoot *os.Root, cacheDir, relBase string, use func(upperDir string) error) error
	RemoveLayer(cacheRoot *os.Root, relBase string) error
}

type DirWorkingLayer struct{}

func (DirWorkingLayer) EnsureLayer(_ context.Context, cacheRoot *os.Root, _, relBase string, _ int64) error {
	parts := strings.Split(relBase, "/")
	cur := ""
	for _, p := range parts {
		if p == "" {
			continue
		}
		if cur == "" {
			cur = p
		} else {
			cur = path.Join(cur, p)
		}
		if err := cacheRoot.Mkdir(cur, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
	}
	for _, sub := range []string{"upper", "work"} {
		if err := cacheRoot.Mkdir(path.Join(relBase, sub), 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
	}
	return nil
}

func (DirWorkingLayer) HasUpperChanges(_ context.Context, cacheRoot *os.Root, _, relBase string) (bool, error) {
	return dirHasEntries(cacheRoot, path.Join(relBase, "upper")), nil
}

func (DirWorkingLayer) WithMountedUpper(_ context.Context, cacheRoot *os.Root, cacheDir, relBase string, use func(upperDir string) error) error {
	if !dirHasEntries(cacheRoot, path.Join(relBase, "upper")) {
		return ErrNoWorkingLayer
	}
	return use(filepath.Join(cacheDir, filepath.FromSlash(path.Join(relBase, "upper"))))
}

func (DirWorkingLayer) RemoveLayer(cacheRoot *os.Root, relBase string) error {
	_ = cacheRoot.Remove(relBase + ".ext4")
	return cacheRoot.RemoveAll(relBase)
}

func (c *CachePool) layerDriver() WorkingLayerDriver {
	if c != nil && c.LayerDriver != nil {
		return c.LayerDriver
	}
	return defaultWorkingLayerDriver()
}

func validateCachePool(part, fsid string, cache *CachePool) error {
	if cache == nil || cache.Root == nil {
		return errors.New("missing WINCACHE Linux image store")
	}
	if !uuid.MatchString(cache.PARTUUID) || strings.Trim(cache.PARTUUID, "0-") == "" || cache.PARTUUID == part || cache.PARTUUID == fsid {
		return errors.New("invalid WINCACHE partition UUID for Linux image store")
	}
	if cache.Dir != "" {
		pinned, err := cache.Root.Stat(".")
		if err != nil {
			return err
		}
		host, err := os.Lstat(cache.Dir)
		if err != nil || !host.IsDir() || !os.SameFile(pinned, host) {
			return errors.New("WINCACHE host path does not match mounted cache directory")
		}
	}
	return nil
}

func checkCacheBinding(entry receipt, cache *CachePool) error {
	if entry.CachePart == "" {
		return nil
	}
	if err := validateCachePool(entry.Part, entry.FS, cache); err != nil {
		return err
	}
	if cache.PARTUUID != entry.CachePart {
		return errors.New("Linux instance WINCACHE PARTUUID does not match mounted WINCACHE partition")
	}
	return nil
}

func requireMatchingCache(entry receipt, cache *CachePool) error {
	if err := checkCacheBinding(entry, cache); err != nil || entry.CachePart == "" {
		return err
	}
	return checkDirectory(cache.Root, cachelayout.LinuxDir(entry.InstanceID))
}

func checkDirectory(root *os.Root, name string) error {
	info, err := root.Lstat(name)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("unsafe Linux storage directory %s", name)
	}
	return nil
}

func cacheDirectory(id, dir string) string {
	switch dir {
	case id:
		return cachelayout.LinuxDir(id)
	case ".import-" + id:
		return ".linux-import-" + id
	default:
		return path.Join(cachelayout.LinuxDir(id), dir)
	}
}

func cacheLayerPath(cache *CachePool, id, logical string) (string, error) {
	var rel string
	switch logical {
	case id + "/draft":
		rel = "draft"
	case id + "/persistent/v0", id + "/persistent/v1":
		rel = strings.TrimPrefix(logical, id+"/")
	default:
		return "", errors.New("invalid Linux working layer")
	}
	base := cachelayout.LinuxDir(id)
	for _, component := range strings.Split(rel+"/upper", "/") {
		base = path.Join(base, component)
		if err := checkDirectory(cache.Root, base); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	return path.Dir(base), nil
}

func ensureCacheLayer(ctx context.Context, entry receipt, slot string, draft bool, cache *CachePool) error {
	if slot != "v0" && (slot != "v1" || len(entry.Manifest.Members) != 6) {
		return errors.New("invalid Linux working slot")
	}
	logical := path.Join(entry.InstanceID, "persistent", slot)
	if draft {
		if entry.Draft == nil || entry.Draft.BaseSlot != slot {
			return errors.New("invalid Linux draft slot")
		}
		logical = path.Join(entry.InstanceID, "draft")
	}
	rel, err := cacheLayerPath(cache, entry.InstanceID, logical)
	if err != nil {
		return err
	}
	return cache.layerDriver().EnsureLayer(ctx, cache.Root, cache.Dir, rel, slotBaseRootBytes(entry, slot))
}

func removeCacheLayer(cache *CachePool, id, logical string) error {
	rel, err := cacheLayerPath(cache, id, logical)
	if err != nil {
		return err
	}
	return cache.layerDriver().RemoveLayer(cache.Root, rel)
}

func openMember(root *os.Root, entry receipt, cache *CachePool, dir, slot, kind string) (*os.File, error) {
	if entry.CachePart != "" && kind == "root.ext4" {
		if err := checkCacheBinding(entry, cache); err != nil {
			return nil, err
		}
		root, dir = cache.Root, cacheDirectory(entry.InstanceID, dir)
	}
	return openSlotFile(root, dir, slot, kind)
}

func OpenCacheImage(root *os.Root, id, slot string) (*os.File, error) {
	if root == nil || !validID(id) || slot != "v0" && slot != "v1" {
		return nil, errors.New("invalid Linux cache image selection")
	}
	return openSlotFile(root, cachelayout.LinuxDir(id), slot, "root.ext4")
}

func openSlotFile(root *os.Root, dir, slot, kind string) (*os.File, error) {
	for _, directory := range []string{dir, path.Join(dir, slot)} {
		if err := checkDirectory(root, directory); err != nil {
			return nil, err
		}
	}
	name := path.Join(dir, slot, kind)
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("unsafe Linux slot member %s", name)
	}
	file, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	if pinned, err := file.Stat(); err != nil || !os.SameFile(info, pinned) || !exclusiveImage(file, pinned) {
		file.Close()
		return nil, fmt.Errorf("Linux slot member changed: %s", name)
	}
	return file, nil
}

func slotBaseRootBytes(entry receipt, slot string) int64 {
	want := strings.ToUpper(slot)
	for _, m := range entry.Manifest.Members {
		if m.Slot == want && m.Kind == "root.ext4" && m.Size > 0 {
			return m.Size
		}
	}
	return 4 << 30
}

func verifySlotIntegrityWithCache(ctx context.Context, p3Root *os.Root, id, slot string, entry receipt, cache *CachePool) error {
	if entry.CachePart == "" {
		return verifySlotIntegrity(ctx, p3Root, id, slot, entry.Manifest.Members)
	}
	if err := requireMatchingCache(entry, cache); err != nil {
		return err
	}
	offset := 0
	if slot == "v1" {
		if len(entry.Manifest.Members) != 6 {
			return errors.New("missing V1 members in manifest")
		}
		offset = 3
	}
	for i := 0; i < 3; i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		expected := entry.Manifest.Members[offset+i]
		f, err := openMember(p3Root, entry, cache, id, slot, expected.Kind)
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

// ImportWithCache imports a Linux bundle. When cache is non-nil, kernel and initrd are stored
// on P3 (root) while multi-GiB root.ext4 images are streamed directly to WINCACHE (cache.Root).
func ImportWithCache(ctx context.Context, root *os.Root, poolDir, part, fsid, name string, source io.ReaderAt, size int64, approved [32]byte, p3Available int64, cache *CachePool) (Row, error) {
	return importWithCache(ctx, root, poolDir, part, fsid, name, source, size, approved, p3Available, cache, nil)
}

func ImportWithHistory(ctx context.Context, root *os.Root, poolDir, part, fsid, name string, source io.ReaderAt, size int64, approved [32]byte, p3Available int64, cache *CachePool, history imagerelease.History) (Row, error) {
	return importWithCache(ctx, root, poolDir, part, fsid, name, source, size, approved, p3Available, cache, &history)
}

func importWithCache(ctx context.Context, root *os.Root, poolDir, part, fsid, name string, source io.ReaderAt, size int64, approved [32]byte, p3Available int64, cache *CachePool, history *imagerelease.History) (Row, error) {
	if cache == nil {
		return importSingle(ctx, root, part, fsid, name, source, size, approved, p3Available, history)
	}
	if err := ctx.Err(); err != nil {
		return Row{}, err
	}
	if !validPool(part, fsid) || !validName(name) {
		return Row{}, errors.New("invalid registered pool or system name")
	}
	if err := validateCachePool(part, fsid, cache); err != nil {
		return Row{}, err
	}
	info, err := linuxbundle.Preview(ctx, source, size)
	if err != nil {
		return Row{}, err
	}
	if info.Digest != approved {
		return Row{}, linuxbundle.ErrApproval
	}
	var p3Needed, cacheNeeded int64
	for _, member := range info.Manifest.Members {
		if member.Size <= 0 {
			return Row{}, errors.New("invalid Linux member size")
		}
		if member.Kind == "root.ext4" {
			cacheNeeded += member.Size
		} else {
			p3Needed += member.Size
		}
	}
	if p3Available < p3Needed || cache.Available < cacheNeeded {
		return Row{}, errors.New("insufficient P3 or WINCACHE space for verified Linux publication")
	}

	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return Row{}, err
	}
	id := hex.EncodeToString(random[:])
	if !validID(id) {
		return Row{}, errors.New("invalid generated ID")
	}
	stage := ".import-" + id
	cacheStage := cacheDirectory(id, stage)
	cacheID := cachelayout.LinuxDir(id)
	if _, err := cache.Root.Lstat(cacheID); !errors.Is(err, os.ErrNotExist) {
		return Row{}, errors.New("cache instance ID collision")
	}
	if err := root.Mkdir(stage, 0700); err != nil {
		return Row{}, err
	}
	defer root.RemoveAll(stage)
	if err := cache.Root.Mkdir(cacheStage, 0700); err != nil {
		return Row{}, err
	}
	defer cache.Root.RemoveAll(cacheStage)

	var outputs []*sparse
	var writers []io.Writer
	defer func() {
		for _, output := range outputs {
			if output.file != nil {
				output.file.Close()
			}
		}
	}()
	for index, member := range info.Manifest.Members {
		slotDir := path.Join(stage, strings.ToLower(member.Slot))
		cacheSlot := path.Join(cacheStage, strings.ToLower(member.Slot))
		if index%3 == 0 {
			if err := root.Mkdir(slotDir, 0700); err != nil {
				return Row{}, err
			}
			if err := cache.Root.Mkdir(cacheSlot, 0700); err != nil {
				return Row{}, err
			}
		}
		targetRoot := root
		if member.Kind == "root.ext4" {
			targetRoot, slotDir = cache.Root, cacheSlot
		}
		file, err := targetRoot.OpenFile(path.Join(slotDir, member.Kind), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
		if err != nil {
			return Row{}, err
		}
		output := &sparse{file: file}
		outputs = append(outputs, output)
		writers = append(writers, output)
	}
	if err := linuxbundle.ExtractTo(ctx, source, size, approved, writers); err != nil {
		return Row{}, err
	}
	for index, output := range outputs {
		if output.size != info.Manifest.Members[index].Size {
			return Row{}, errors.New("truncated Linux publication")
		}
		if err := output.file.Truncate(output.size); err != nil {
			return Row{}, err
		}
		if err := output.file.Sync(); err != nil {
			return Row{}, err
		}
		if err := output.file.Close(); err != nil {
			return Row{}, err
		}
		output.file = nil
	}

	manifest := info.Manifest
	finalDigest := approved
	if cache.PrepareSlot != nil {
		manifest.Members = append([]linuxbundle.Member(nil), info.Manifest.Members...)
		if poolDir == "" || cache.Dir == "" {
			return Row{}, errors.New("host poolDir and cache.Dir are required for PrepareSlot")
		}
		slots := []string{"v0"}
		if len(manifest.Members) == 6 {
			slots = append(slots, "v1")
		}
		for idx, slot := range slots {
			kPath := filepath.Join(poolDir, filepath.FromSlash(path.Join(stage, slot, "kernel")))
			iPath := filepath.Join(poolDir, filepath.FromSlash(path.Join(stage, slot, "initrd")))
			rPath := filepath.Join(cache.Dir, cacheStage, slot, "root.ext4")
			if err := cache.PrepareSlot(ctx, kPath, iPath, rPath); err != nil {
				return Row{}, err
			}
			slotLabel := strings.ToUpper(slot)
			measuredInitrd, err := measureStagedMember(root, slotLabel, "initrd", path.Join(stage, slot, "initrd"))
			if err != nil {
				return Row{}, err
			}
			manifest.Members[idx*3+1] = measuredInitrd
			measuredRoot, err := measureStagedMember(cache.Root, slotLabel, "root.ext4", path.Join(cacheStage, slot, "root.ext4"))
			if err != nil {
				return Row{}, err
			}
			manifest.Members[idx*3+2] = measuredRoot
		}
		finalDigest, err = linuxbundle.ManifestDigest(manifest)
		if err != nil {
			return Row{}, err
		}
	}

	entry := receipt{
		InstanceID: id,
		Name:       name,
		Part:       part,
		FS:         fsid,
		CachePart:  cache.PARTUUID,
		Digest:     hex.EncodeToString(finalDigest[:]),
		Manifest:   manifest,
	}
	if finalDigest != approved {
		entry.Source = &info.Manifest
	}
	if history != nil {
		if err := importLANHistory(ctx, root, cache, stage, &entry, *history); err != nil {
			return Row{}, err
		}
	}
	body, err := json.Marshal(entry)
	if err != nil {
		return Row{}, err
	}
	file, err := root.OpenFile(stage+"/instance.json", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return Row{}, err
	}
	_, err = file.Write(body)
	if err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return Row{}, err
	}
	for _, directory := range []string{stage + "/v0", stage + "/v1", stage} {
		if directory == stage+"/v1" && len(manifest.Members) == 3 {
			continue
		}
		if err := syncDirectory(cache.Root, cacheStage+strings.TrimPrefix(directory, stage)); err != nil {
			return Row{}, err
		}
		if err := syncDirectory(root, directory); err != nil {
			return Row{}, err
		}
	}
	if err := ctx.Err(); err != nil {
		return Row{}, err
	}
	if _, err := root.Lstat(id); !errors.Is(err, os.ErrNotExist) {
		return Row{}, errors.New("instance ID collision")
	}
	if _, err := cache.Root.Lstat(cacheID); !errors.Is(err, os.ErrNotExist) {
		return Row{}, errors.New("cache instance ID collision")
	}
	if err := cache.Root.Rename(cacheStage, cacheID); err != nil {
		return Row{}, err
	}
	if err := syncDirectory(cache.Root, "."); err != nil {
		return Row{}, errors.Join(err, cache.Root.RemoveAll(cacheID))
	}
	if err := root.Rename(stage, id); err != nil {
		return Row{}, errors.Join(err, cache.Root.RemoveAll(cacheID))
	}
	return entry.row(), syncDirectory(root, ".")
}

// EnsureWorkingLayerWithCache pre-creates the ext4 loop working-layer image on WINCACHE
// before a persist or draft boot so initramfs never needs mkfs.ext4.
func EnsureWorkingLayerWithCache(ctx context.Context, root *os.Root, id, slot string, isDraft bool, cache *CachePool) error {
	entry, err := loadReceipt(root, id)
	if err != nil {
		return err
	}
	if entry.CachePart == "" {
		return nil
	}
	if err := requireMatchingCache(entry, cache); err != nil {
		return err
	}
	return ensureCacheLayer(ctx, entry, slot, isDraft, cache)
}

func InspectLayersWithCache(ctx context.Context, root *os.Root, id string, cache *CachePool) (LayerState, error) {
	entry, err := loadReceipt(root, id)
	if err != nil {
		return LayerState{}, err
	}
	if entry.CachePart == "" {
		return InspectLayers(root, id)
	}
	if err := requireMatchingCache(entry, cache); err != nil {
		return LayerState{}, err
	}
	row := entry.row()
	state := layerSummary(row)
	hasV1 := state.HasV1
	if _, err := root.Lstat(path.Join(id, "draft", "armed")); err == nil {
		state.DraftArmed = true
	}
	candidates := []string{row.DefaultSlot}
	if row.DefaultSlot == "v1" || hasV1 {
		candidates = []string{"v0", "v1"}
	}
	drv := cache.layerDriver()
	for _, slot := range candidates {
		rel, err := cacheLayerPath(cache, id, path.Join(id, "persistent", slot))
		if err != nil {
			return LayerState{}, err
		}
		changed, err := drv.HasUpperChanges(ctx, cache.Root, cache.Dir, rel)
		if err != nil {
			return LayerState{}, err
		}
		if changed {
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

func BeginDraftWithCache(ctx context.Context, root *os.Root, id string, cache *CachePool) (Row, error) {
	if err := requireNoPendingTx(root, id); err != nil {
		return Row{}, err
	}
	entry, err := loadReceipt(root, id)
	if err != nil {
		return Row{}, err
	}
	if entry.CachePart == "" {
		return BeginDraft(root, id)
	}
	if err := requireMatchingCache(entry, cache); err != nil {
		return Row{}, err
	}
	latestSlot := "v0"
	if len(entry.Manifest.Members) == 6 {
		latestSlot = "v1"
	}
	if entry.Draft == nil {
		entry.Draft = &Draft{
			BaseSlot:     latestSlot,
			BaseRevision: entry.Manifest.Release.Revision,
			BaseDigest:   entry.Digest,
		}
	}
	if err := root.Mkdir(path.Join(id, "draft"), 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return Row{}, err
	}
	if err := ensureCacheLayer(ctx, entry, entry.Draft.BaseSlot, true, cache); err != nil {
		return Row{}, err
	}
	if err := writeReceiptAtomic(root, id, entry); err != nil {
		return Row{}, err
	}
	return Get(root, id)
}

func DiscardDraftWithCache(root *os.Root, id string, cache *CachePool) (Row, error) {
	if err := requireNoPendingTx(root, id); err != nil {
		return Row{}, err
	}
	entry, err := loadReceipt(root, id)
	if err != nil {
		return Row{}, err
	}
	if entry.CachePart == "" {
		return DiscardDraft(root, id)
	}
	if err := requireMatchingCache(entry, cache); err != nil {
		return Row{}, err
	}
	if entry.Draft == nil {
		return entry.row(), nil
	}
	if err := removeCacheLayer(cache, id, path.Join(id, "draft")); err != nil {
		return Row{}, err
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

func PublishDraftWithCache(ctx context.Context, root *os.Root, poolDir, id string, merger RootMerger, p3Available int64, cache *CachePool) (Row, error) {
	if err := requireNoPendingTx(root, id); err != nil {
		return Row{}, err
	}
	entry, err := loadReceipt(root, id)
	if err != nil {
		return Row{}, err
	}
	if entry.CachePart == "" {
		return PublishDraft(ctx, root, poolDir, id, merger, p3Available)
	}
	if err := requireMatchingCache(entry, cache); err != nil {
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
	return publishMergedV1WithCache(ctx, root, poolDir, id, entry, entry.Draft.BaseSlot, path.Join(id, "draft"), merger, p3Available, cache, true)
}

func SwitchModeWithCache(ctx context.Context, root *os.Root, poolDir, id, targetMode, action string, merger RootMerger, p3Available int64, cache *CachePool) (Row, error) {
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
	if entry.CachePart == "" {
		return SwitchMode(ctx, root, poolDir, id, targetMode, action, merger, p3Available)
	}
	if err := requireMatchingCache(entry, cache); err != nil {
		return Row{}, err
	}
	if targetMode == "persist" {
		slot := entry.DefaultSlot
		if slot == "" {
			slot = "v0"
			if len(entry.Manifest.Members) == 6 {
				slot = "v1"
			}
		}
		if err := ensureCacheLayer(ctx, entry, slot, false, cache); err != nil {
			return Row{}, err
		}
		entry.DefaultMode = "persist"
		if err := writeReceiptAtomic(root, id, entry); err != nil {
			return Row{}, err
		}
		return Get(root, id)
	}
	if action == "cancel" {
		return Get(root, id)
	}
	layers, err := InspectLayersWithCache(ctx, root, id, cache)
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
		if err := removeCacheLayer(cache, id, path.Join(id, "persistent", layers.PersistentSlot)); err != nil {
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
		return publishMergedV1WithCache(ctx, root, poolDir, id, entry, layers.PersistentSlot, path.Join(id, "persistent", layers.PersistentSlot), merger, p3Available, cache, false)
	default:
		return Row{}, errors.New("persistent working layer exists; choose save, discard or cancel")
	}
}

func publishMergedV1WithCache(ctx context.Context, root *os.Root, poolDir, id string, entry receipt, baseSlot, consumeRelBase string, merger RootMerger, p3Available int64, cache *CachePool, clearDraft bool) (Row, error) {
	if err := ctx.Err(); err != nil {
		return Row{}, err
	}
	if merger == nil {
		merger = DefaultMerger()
	}
	drv := cache.layerDriver()
	layer, err := cacheLayerPath(cache, id, consumeRelBase)
	if err != nil {
		return Row{}, err
	}
	changed, err := drv.HasUpperChanges(ctx, cache.Root, cache.Dir, layer)
	if err != nil {
		return Row{}, err
	}
	if !changed {
		return Row{}, ErrNoWorkingLayer
	}
	if err := verifySlotIntegrityWithCache(ctx, root, id, "v0", entry, cache); err != nil {
		return Row{}, fmt.Errorf("V0 integrity check failed: %w", err)
	}
	if baseSlot == "v1" {
		if err := verifySlotIntegrityWithCache(ctx, root, id, "v1", entry, cache); err != nil {
			return Row{}, fmt.Errorf("V1 base integrity check failed: %w", err)
		}
	}
	baseOffset := 0
	if baseSlot == "v1" {
		baseOffset = 3
	}
	p3Req := entry.Manifest.Members[baseOffset].Size + entry.Manifest.Members[baseOffset+1].Size
	cacheReq := entry.Manifest.Members[baseOffset+2].Size
	if p3Available < p3Req || cache.Available < cacheReq {
		return Row{}, ErrInsufficientSpace
	}

	var nonceBytes [8]byte
	if _, err := rand.Read(nonceBytes[:]); err != nil {
		return Row{}, err
	}
	stageRel := fmt.Sprintf(".publish-%s-%x", id, nonceBytes)
	stageV1Rel := path.Join(stageRel, "v1")
	cacheStage := cacheDirectory(id, stageRel)
	cacheV1 := path.Join(cacheStage, "v1")
	if err := root.Mkdir(stageRel, 0700); err != nil {
		return Row{}, err
	}
	if err := root.Mkdir(stageV1Rel, 0700); err != nil {
		_ = root.RemoveAll(stageRel)
		return Row{}, err
	}
	if err := cache.Root.Mkdir(cacheStage, 0700); err != nil {
		_ = root.RemoveAll(stageRel)
		return Row{}, err
	}
	if err := cache.Root.Mkdir(cacheV1, 0700); err != nil {
		_ = root.RemoveAll(stageRel)
		_ = cache.Root.RemoveAll(cacheStage)
		return Row{}, err
	}
	defer root.RemoveAll(stageRel)
	defer cache.Root.RemoveAll(cacheStage)

	p3Host := func(rel string) string { return filepath.Join(poolDir, filepath.FromSlash(rel)) }
	cacheHost := func(rel string) string { return filepath.Join(cache.Dir, filepath.FromSlash(rel)) }

	err = drv.WithMountedUpper(ctx, cache.Root, cache.Dir, layer, func(upperDir string) error {
		in := MergeInput{
			BaseKernelPath: p3Host(path.Join(id, baseSlot, "kernel")),
			BaseInitrdPath: p3Host(path.Join(id, baseSlot, "initrd")),
			BaseRootPath:   cacheHost(path.Join(cachelayout.LinuxDir(id), baseSlot, "root.ext4")),
			UpperDir:       upperDir,
			OutKernelPath:  p3Host(path.Join(stageV1Rel, "kernel")),
			OutInitrdPath:  p3Host(path.Join(stageV1Rel, "initrd")),
			OutRootPath:    cacheHost(path.Join(cacheV1, "root.ext4")),
		}
		return merger.Merge(ctx, in)
	})
	if err != nil {
		return Row{}, err
	}
	if cache.PrepareSlot != nil {
		if err := cache.PrepareSlot(
			ctx,
			p3Host(path.Join(stageV1Rel, "kernel")),
			p3Host(path.Join(stageV1Rel, "initrd")),
			cacheHost(path.Join(cacheV1, "root.ext4")),
		); err != nil {
			return Row{}, err
		}
	}

	mKernel, err := measureStagedMember(root, "V1", "kernel", path.Join(stageV1Rel, "kernel"))
	if err != nil {
		return Row{}, err
	}
	mInitrd, err := measureStagedMember(root, "V1", "initrd", path.Join(stageV1Rel, "initrd"))
	if err != nil {
		return Row{}, err
	}
	mRoot, err := measureStagedMember(cache.Root, "V1", "root.ext4", path.Join(cacheV1, "root.ext4"))
	if err != nil {
		return Row{}, err
	}
	if p3Available < mKernel.Size+mInitrd.Size || cache.Available < mRoot.Size {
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
	next.Manifest.Members = append(next.Manifest.Members, mKernel, mInitrd, mRoot)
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

	return commitV1(ctx, root, cache, entry, next, stageRel, consumeRelBase)
}

func DeleteWithCache(root *os.Root, id string, cache *CachePool) error {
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
	if entry.CachePart == "" {
		return Delete(root, id)
	}
	if err := requireMatchingCache(entry, cache); err != nil {
		return err
	}
	if entry.Draft != nil {
		return ErrDraftActive
	}
	tombstone := ".deleting-" + id
	cacheID := cachelayout.LinuxDir(id)
	cacheTomb := ".linux-deleting-" + id
	if _, err := cache.Root.Lstat(cacheTomb); !errors.Is(err, os.ErrNotExist) {
		return ErrPendingTx
	}
	if err := cache.Root.Rename(cacheID, cacheTomb); err != nil {
		return err
	}
	if err := syncDirectory(cache.Root, "."); err != nil {
		return errors.Join(err, cache.Root.Rename(cacheTomb, cacheID))
	}
	if err := root.Rename(id, tombstone); err != nil {
		return errors.Join(err, cache.Root.Rename(cacheTomb, cacheID))
	}
	if err := syncDirectory(root, "."); err != nil {
		return err
	}
	if DeleteFaultHook != nil {
		if err := DeleteFaultHook("after-rename-tombstone"); err != nil {
			return err
		}
	}
	if err := cache.Root.RemoveAll(cacheTomb); err != nil {
		return err
	}
	if err := syncDirectory(cache.Root, "."); err != nil {
		return err
	}
	if err := root.RemoveAll(tombstone); err != nil {
		return err
	}
	return syncDirectory(root, ".")
}

func recoverCacheDirectory(root *os.Root, cache *CachePool, id, dir string, deleting bool) error {
	if _, err := root.Lstat(id); !errors.Is(err, os.ErrNotExist) {
		return ErrPendingTx
	}
	if err := checkDirectory(root, dir); err != nil {
		return err
	}
	cacheDir := cacheDirectory(id, dir)
	if deleting {
		row, err := getInDirectory(root, id, dir)
		if err != nil {
			return err
		}
		if row.CachePARTUUID == "" {
			return root.RemoveAll(dir)
		}
		if cache == nil || cache.Root == nil || cache.PARTUUID != row.CachePARTUUID {
			return errors.New("missing matching WINCACHE for Linux deletion")
		}
		cacheDir = ".linux-deleting-" + id
	}
	if cache != nil && cache.Root != nil {
		if _, err := cache.Root.Lstat(cachelayout.LinuxDir(id)); !errors.Is(err, os.ErrNotExist) {
			return ErrPendingTx
		}
		if err := checkDirectory(cache.Root, cacheDir); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err := cache.Root.RemoveAll(cacheDir); err != nil {
			return err
		}
		if err := syncDirectory(cache.Root, "."); err != nil {
			return err
		}
	}
	return root.RemoveAll(dir)
}

func RecoverWithCache(ctx context.Context, root *os.Root, cache *CachePool) error {
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	items, err := dir.ReadDir(-1)
	dir.Close()
	if err != nil {
		return err
	}
	for _, item := range items {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := item.Name()
		if id, ok := strings.CutPrefix(name, ".deleting-"); ok && validID(id) {
			if err := recoverCacheDirectory(root, cache, id, name, true); err != nil {
				return err
			}
			continue
		}
		if id, ok := strings.CutPrefix(name, ".import-"); ok && validID(id) {
			if err := recoverCacheDirectory(root, cache, id, name, false); err != nil {
				return err
			}
			continue
		}
		if !validID(name) {
			continue
		}
		if cache != nil && cache.Root != nil {
			tomb := ".linux-deleting-" + name
			if err := checkDirectory(cache.Root, tomb); err == nil {
				entry, err := loadReceipt(root, name)
				if err != nil || entry.CachePart == "" || checkCacheBinding(entry, cache) != nil {
					return ErrPendingTx
				}
				live := cachelayout.LinuxDir(name)
				if _, err := cache.Root.Lstat(live); !errors.Is(err, os.ErrNotExist) {
					return ErrPendingTx
				}
				if err := cache.Root.Rename(tomb, live); err != nil {
					return err
				}
				if err := syncDirectory(cache.Root, "."); err != nil {
					return err
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		txPath := path.Join(name, txFileName)
		if _, err := root.Lstat(txPath); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		if err := RecoverInstanceWithCache(ctx, root, name, cache); err != nil {
			return err
		}
	}
	return syncDirectory(root, ".")
}

func ExportWithCache(ctx context.Context, root *os.Root, id string, format linuxbundle.Format, out io.Writer, cache *CachePool) (linuxbundle.Info, error) {
	if err := ctx.Err(); err != nil {
		return linuxbundle.Info{}, err
	}
	if err := requireNoPendingTx(root, id); err != nil {
		return linuxbundle.Info{}, err
	}
	entry, err := loadReceipt(root, id)
	if err != nil {
		return linuxbundle.Info{}, err
	}
	if entry.CachePart == "" {
		return Export(ctx, root, id, format, out)
	}
	if err := requireMatchingCache(entry, cache); err != nil {
		return linuxbundle.Info{}, err
	}
	if entry.Draft != nil {
		return linuxbundle.Info{}, ErrDraftActive
	}
	if err := verifySlotIntegrityWithCache(ctx, root, id, "v0", entry, cache); err != nil {
		return linuxbundle.Info{}, err
	}
	if len(entry.Manifest.Members) == 6 {
		if err := verifySlotIntegrityWithCache(ctx, root, id, "v1", entry, cache); err != nil {
			return linuxbundle.Info{}, err
		}
	}
	var files []*os.File
	defer func() {
		for _, f := range files {
			f.Close()
		}
	}()
	var inputs []linuxbundle.Input
	for _, member := range entry.Manifest.Members {
		slotDir := "v0"
		if member.Slot == "V1" {
			slotDir = "v1"
		}
		f, err := openMember(root, entry, cache, id, slotDir, member.Kind)
		if err != nil {
			return linuxbundle.Info{}, err
		}
		files = append(files, f)
		inputs = append(inputs, linuxbundle.Input{
			Slot:   member.Slot,
			Kind:   member.Kind,
			Size:   member.Size,
			Reader: f,
		})
	}
	return linuxbundle.Pack(ctx, out, format, entry.Manifest.Release, inputs)
}

func ApplyIncrementalWithCache(ctx context.Context, root *os.Root, poolDir, id string, source io.ReaderAt, size int64, approved [32]byte, p3Available int64, cache *CachePool) (Row, error) {
	return applyIncremental(ctx, root, poolDir, id, source, size, approved, p3Available, cache, nil)
}

func ApplyIncrementalWithHistory(ctx context.Context, root *os.Root, poolDir, id string, source io.ReaderAt, size int64, approved [32]byte, p3Available int64, cache *CachePool, history imagerelease.History) (Row, error) {
	return applyIncremental(ctx, root, poolDir, id, source, size, approved, p3Available, cache, &history)
}

func applyIncremental(ctx context.Context, root *os.Root, poolDir, id string, source io.ReaderAt, size int64, approved [32]byte, p3Available int64, cache *CachePool, history *imagerelease.History) (Row, error) {
	if err := ctx.Err(); err != nil {
		return Row{}, err
	}
	if err := requireNoPendingTx(root, id); err != nil {
		return Row{}, err
	}
	current, err := loadReceipt(root, id)
	if err != nil {
		return Row{}, err
	}
	if current.CachePart == "" {
		cache = nil
	}
	if err := requireMatchingCache(current, cache); err != nil {
		return Row{}, err
	}
	if current.Draft != nil {
		return Row{}, ErrDraftActive
	}
	info, err := linuxbundle.Preview(ctx, source, size)
	if err != nil {
		return Row{}, err
	}
	if info.Digest != approved {
		return Row{}, linuxbundle.ErrApproval
	}
	incoming := info.Manifest
	if history != nil {
		if err := checkLANParent(ctx, root, cache, current, incoming, *history); err != nil {
			return Row{}, err
		}
	} else {
		if err := checkIncrementalParent(current, incoming); err != nil {
			return Row{}, err
		}
		if err := verifySlotIntegrityWithCache(ctx, root, id, "v0", current, cache); err != nil {
			return Row{}, err
		}
	}
	p3Req := incoming.Members[3].Size + incoming.Members[4].Size
	cacheReq := incoming.Members[5].Size
	if cache == nil {
		p3Req += cacheReq
	}
	if p3Available < p3Req || cache != nil && cache.Available < cacheReq {
		return Row{}, ErrInsufficientSpace
	}

	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return Row{}, err
	}
	stageRel := fmt.Sprintf(".inc-%s-%x", id, nonce)
	stageV1Rel := path.Join(stageRel, "v1")
	cacheStage := cacheDirectory(id, stageRel)
	cacheV1 := path.Join(cacheStage, "v1")
	if err := root.Mkdir(stageRel, 0700); err != nil {
		return Row{}, err
	}
	defer root.RemoveAll(stageRel)
	if err := root.Mkdir(stageV1Rel, 0700); err != nil {
		return Row{}, err
	}
	if cache != nil {
		if err := cache.Root.Mkdir(cacheStage, 0700); err != nil {
			return Row{}, err
		}
		defer cache.Root.RemoveAll(cacheStage)
		if err := cache.Root.Mkdir(cacheV1, 0700); err != nil {
			return Row{}, err
		}
	}

	var v1Outputs []*sparse
	writers := []io.Writer{io.Discard, io.Discard, io.Discard}
	defer func() {
		for _, out := range v1Outputs {
			if out.file != nil {
				out.file.Close()
			}
		}
	}()
	for i := 3; i < 6; i++ {
		member := incoming.Members[i]
		targetRoot, targetDir := root, stageV1Rel
		if cache != nil && member.Kind == "root.ext4" {
			targetRoot, targetDir = cache.Root, cacheV1
		}
		f, err := targetRoot.OpenFile(path.Join(targetDir, member.Kind), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
		if err != nil {
			return Row{}, err
		}
		sp := &sparse{file: f}
		v1Outputs = append(v1Outputs, sp)
		writers = append(writers, sp)
	}
	if err := linuxbundle.ExtractTo(ctx, source, size, approved, writers); err != nil {
		return Row{}, err
	}
	for i, sp := range v1Outputs {
		want := incoming.Members[3+i].Size
		if sp.size != want {
			return Row{}, errors.New("truncated Linux V1 incremental member")
		}
		if err := sp.file.Truncate(sp.size); err != nil {
			return Row{}, err
		}
		if err := sp.file.Sync(); err != nil {
			return Row{}, err
		}
		if err := sp.file.Close(); err != nil {
			return Row{}, err
		}
		sp.file = nil
	}

	finalManifest := incoming
	finalManifest.Members = append([]linuxbundle.Member{}, current.Manifest.Members[:3]...)
	finalManifest.Members = append(finalManifest.Members, incoming.Members[3:]...)
	if cache != nil && cache.PrepareSlot != nil {
		if poolDir == "" || cache.Dir == "" {
			return Row{}, errors.New("host poolDir and cache.Dir are required for PrepareSlot")
		}
		if err := cache.PrepareSlot(
			ctx,
			filepath.Join(poolDir, filepath.FromSlash(path.Join(stageV1Rel, "kernel"))),
			filepath.Join(poolDir, filepath.FromSlash(path.Join(stageV1Rel, "initrd"))),
			filepath.Join(cache.Dir, filepath.FromSlash(cacheV1), "root.ext4"),
		); err != nil {
			return Row{}, err
		}
		mInitrd, err := measureStagedMember(root, "V1", "initrd", path.Join(stageV1Rel, "initrd"))
		if err != nil {
			return Row{}, err
		}
		finalManifest.Members[4] = mInitrd
		mRoot, err := measureStagedMember(cache.Root, "V1", "root.ext4", path.Join(cacheV1, "root.ext4"))
		if err != nil {
			return Row{}, err
		}
		finalManifest.Members[5] = mRoot
		if p3Available < finalManifest.Members[3].Size+mInitrd.Size || cache.Available < mRoot.Size {
			return Row{}, ErrInsufficientSpace
		}
	}
	if finalManifest.Release.Revision > 1 {
		finalManifest.Release.ParentSHA256 = current.Digest
	}
	finalDigest, err := linuxbundle.ManifestDigest(finalManifest)
	if err != nil {
		return Row{}, err
	}
	next := current
	next.Manifest = finalManifest
	next.Digest = hex.EncodeToString(finalDigest[:])
	next.DefaultSlot = "v1"
	next.Source = nil
	if finalDigest != approved {
		next.Source = &incoming
	}
	if history != nil {
		if err := acceptLANHead(ctx, root, cache, stageRel, &next, *history); err != nil {
			return Row{}, err
		}
	}
	return commitV1(ctx, root, cache, current, next, stageRel, "")
}
