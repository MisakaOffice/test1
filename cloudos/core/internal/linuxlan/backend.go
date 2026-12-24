package linuxlan

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"clouddesktop/cloudos/core/internal/factorynative"
	"clouddesktop/cloudos/core/internal/imagebundle"
	"clouddesktop/cloudos/core/internal/imagerelease"
	"clouddesktop/cloudos/core/internal/linuxbundle"
	"clouddesktop/cloudos/core/internal/linuxstore"
)

const (
	slotStreamMagic = "CLDLNXSL"
	slotHeaderSize  = 4096
	lanSystemPrefix = "linux-"
)

type slotStreamHeader struct {
	Slot      string               `json:"slot"`
	SystemID  string               `json:"systemID"`
	LineageID string               `json:"lineageID"`
	Revision  uint64               `json:"revision"`
	Members   []linuxbundle.Member `json:"members"`
}

type LinuxBackend struct {
	PoolDir        string
	CacheDir       string
	ScratchDir     string
	PoolPARTUUID   string
	FSUUID         string
	CachePARTUUID  string
	SystemID       string
	InstanceID     string
	DefaultName    string
	FreeBytes      uint64
	CacheFreeBytes uint64
	SpaceKnown     bool
	PrepareSlot    func(ctx context.Context, kernelPath, initrdPath, rootExt4Path string) error
	ValidateSlot   func(ctx context.Context, kernelPath, initrdPath, rootExt4Path string) error

	mu     sync.Mutex
	staged map[string]string
}

func (b *LinuxBackend) domainSystemID(sys string) string {
	return lanSystemPrefix + sys
}

func (b *LinuxBackend) rawSystemID(domainSys string) (string, bool) {
	raw, ok := strings.CutPrefix(domainSys, lanSystemPrefix)
	return raw, ok && imagerelease.ValidSystemID(raw) && imagerelease.ValidSystemID(domainSys)
}

type snapshot struct {
	state factorynative.DistributionState
	row   linuxstore.Row
	base  slotView
	child slotView
	files openFiles
	prior openFiles
	pool  uint64
}

func (snap *snapshot) close() {
	snap.files.close()
	snap.prior.close()
}

func (snap *snapshot) sources() imagebundle.ExportRequest {
	request := imagebundle.ExportRequest{V0: snap.base.source}
	if snap.state.V1Digest != "" {
		request.V1 = &snap.child.source
	}
	return request
}

func (b *LinuxBackend) inspectLocked(ctx context.Context, snap *snapshot) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	snap.pool = b.FreeBytes
	if !b.SpaceKnown && b.FreeBytes == 0 && b.CachePARTUUID == "" && b.CacheDir == "" {
		snap.pool = availableBytes(b.PoolDir)
	}
	state := &snap.state
	state.SystemID, state.FreeBytes = b.domainSystemID(b.SystemID), snap.pool
	if b.CachePARTUUID != "" {
		state.FreeBytes = b.CacheFreeBytes
	}
	if b.InstanceID == "" {
		state.Empty = true
		return nil
	}
	root, err := os.OpenRoot(b.PoolDir)
	if err != nil {
		return err
	}
	defer root.Close()
	row, err := linuxstore.Get(root, b.InstanceID)
	if err != nil {
		return err
	}
	snap.row = row
	state.SystemID, state.Draft, state.Pending = b.domainSystemID(row.SystemID), row.Draft != nil, row.HasPendingTx
	if !imagerelease.ValidSystemID(state.SystemID) || b.SystemID != "" && row.SystemID != b.SystemID {
		return errors.New("invalid Linux LAN system identity")
	}
	if state.Pending {
		return nil
	}
	var cache *os.Root
	if row.CachePARTUUID != "" {
		if row.CachePARTUUID != b.CachePARTUUID || b.CacheDir == "" {
			return errors.New("Linux instance WINCACHE does not match mounted cache")
		}
		cache, err = os.OpenRoot(b.CacheDir)
		if err != nil {
			return err
		}
		defer cache.Close()
	}
	snap.base, err = snap.files.published(ctx, root, cache, row, "V0")
	if err != nil {
		return err
	}
	state.V0Bytes, state.V0Digest = snap.base.source.Size, snap.base.source.SHA256
	if len(row.Members) == 6 {
		snap.child, err = snap.prior.published(ctx, root, cache, row, "V1")
		if err != nil {
			return err
		}
		state.V1Bytes, state.V1Digest = snap.child.source.Size, snap.child.source.SHA256
		history, err := linuxstore.LANHistory(root, row.InstanceID, state.V0Digest, state.V1Digest)
		if err != nil {
			return err
		}
		state.Release = &history
	}
	return ctx.Err()
}

func (b *LinuxBackend) Inspect(ctx context.Context) (factorynative.DistributionState, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var snap snapshot
	defer snap.close()
	if err := b.inspectLocked(ctx, &snap); err != nil {
		return factorynative.DistributionState{}, err
	}
	return snap.state, nil
}

func (b *LinuxBackend) Export(ctx context.Context, use func(imagebundle.Manifest, imagebundle.ExportRequest) error) error {
	var snap snapshot
	defer snap.close()
	b.mu.Lock()
	err := b.inspectLocked(ctx, &snap)
	b.mu.Unlock()
	if err != nil {
		return err
	}
	state := snap.state
	if state.Empty || state.Draft || state.Pending {
		return errors.New("Linux instance is empty or has an unfinished draft/transaction")
	}
	manifest := imagebundle.Manifest{
		Version: 1, SystemID: state.SystemID, DefaultSlot: imagebundle.SlotV0,
		V0: imagebundle.Member{Slot: imagebundle.SlotV0, SHA256: state.V0Digest, Size: state.V0Bytes, VirtualSize: state.V0Bytes},
	}
	if state.Release != nil {
		manifest.DefaultSlot, manifest.Release = imagebundle.SlotV1, state.Release
		manifest.V1 = &imagebundle.Member{Slot: imagebundle.SlotV1, SHA256: state.V1Digest, Size: state.V1Bytes, VirtualSize: state.V1Bytes}
	}
	return use(manifest, snap.sources())
}

func (b *LinuxBackend) preview(snap *snapshot, incoming imagebundle.Manifest) factorynative.DistributionPreview {
	state := snap.state
	preview := factorynative.DistributionPreview{State: state, FreeBytes: state.FreeBytes}
	block := func(action, reason string) factorynative.DistributionPreview {
		preview.Action, preview.Reason = action, reason
		return preview
	}
	if _, ok := b.rawSystemID(incoming.SystemID); !ok || incoming.SystemID != state.SystemID {
		return block("blocked", "操作系统类型或系统标识不匹配")
	}
	if state.Draft || state.Pending {
		return block("blocked", "接收端有未完成草稿或事务")
	}
	if incoming.V0.Slot != imagebundle.SlotV0 || incoming.V0.Size < slotHeaderSize || incoming.V0.Size > imagebundle.MaxMemberSize || incoming.V1 == nil && incoming.Release != nil {
		return block("blocked", "无效的 Linux V0 清单")
	}
	if incoming.V1 != nil && (incoming.V1.Slot != imagebundle.SlotV1 || incoming.V1.Size < slotHeaderSize || incoming.V1.Size > imagebundle.MaxMemberSize || incoming.Release == nil || incoming.Release.Match(incoming.SystemID, incoming.V0.SHA256, incoming.V1.SHA256) != nil) {
		return block("blocked", "缺少或无效的 V1 发布历史")
	}
	switch {
	case state.Empty:
		preview.Action = "full"
	case state.V0Digest != incoming.V0.SHA256 || state.V0Bytes != incoming.V0.Size:
		return block("base-mismatch", "V0 根还原点不匹配")
	case incoming.V1 == nil:
		if state.V1Digest != "" {
			return block("ahead", "本机已包含更高版本 V1")
		}
		preview.Action = "synced"
	case state.V1Digest == "":
		head, _ := incoming.Release.Latest()
		if head.LineageID != snap.row.LineageID {
			return block("conflict", "谱系分叉，拒绝覆盖")
		}
		preview.Action = "v1-only"
	default:
		relation := imagerelease.Compare(*state.Release, *incoming.Release)
		switch relation.Relation {
		case imagerelease.Same:
			if state.V1Digest != incoming.V1.SHA256 || state.V1Bytes != incoming.V1.Size {
				return block("conflict", "V1 内容不匹配")
			}
			preview.Action = "synced"
		case imagerelease.Behind:
			preview.Action, preview.Behind = "delta", relation.Distance
		default:
			return block("conflict", "发布历史分叉或版本落后，拒绝覆盖")
		}
	}
	preview.CanInstall = true
	return preview
}

func (b *LinuxBackend) checkSpace(snap *snapshot, incoming imagebundle.Manifest, preview *factorynative.DistributionPreview) {
	if !preview.CanInstall || preview.Action == "synced" {
		return
	}
	var need uint64
	if snap.state.Empty {
		need = uint64(incoming.V0.Size)
	}
	if incoming.V1 != nil {
		need += uint64(incoming.V1.Size)
	}
	if snap.pool == 0 || need > preview.FreeBytes || (b.CacheDir == "") != (b.CachePARTUUID == "") {
		preview.CanInstall, preview.Reason = false, "Linux 存储池或暂存卷空间不足"
	}
}

func stageToken(image imagebundle.Manifest) string {
	data, _ := json.Marshal(image)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:16])
}

func (b *LinuxBackend) Preview(ctx context.Context, incoming imagebundle.Manifest) (factorynative.DistributionPreview, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var snap snapshot
	defer snap.close()
	if err := b.inspectLocked(ctx, &snap); err != nil {
		return factorynative.DistributionPreview{}, err
	}
	preview := b.preview(&snap, incoming)
	b.checkSpace(&snap, incoming, &preview)
	if !preview.CanInstall || preview.Action == "synced" {
		return preview, nil
	}
	if b.ScratchDir == "" {
		return factorynative.DistributionPreview{}, errors.New("missing Linux LAN scratch directory")
	}
	preview.Token = stageToken(incoming)
	if b.staged == nil {
		b.staged = map[string]string{}
	}
	b.staged[preview.Token] = "stage-" + preview.Token
	return preview, nil
}

func (b *LinuxBackend) stagePath(image imagebundle.Manifest, token string) (string, error) {
	name := b.staged[token]
	if name == "" || b.ScratchDir == "" || token != stageToken(image) {
		return "", errors.New("unknown Linux LAN staging token")
	}
	return filepath.Join(b.ScratchDir, name), nil
}

func (b *LinuxBackend) Stage(ctx context.Context, image imagebundle.Manifest, token string, use factorynative.DistributionUse) error {
	var snap snapshot
	defer snap.close()
	b.mu.Lock()
	stageDir, err := b.stagePath(image, token)
	if err == nil {
		err = b.inspectLocked(ctx, &snap)
	}
	if err == nil {
		preview := b.preview(&snap, image)
		b.checkSpace(&snap, image, &preview)
		if !preview.CanInstall || preview.Action == "synced" {
			err = errors.New("Linux LAN staging target changed or insufficient space")
		}
	}
	b.mu.Unlock()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(stageDir, 0700); err != nil {
		return err
	}
	if info, err := os.Lstat(stageDir); err != nil || !info.IsDir() {
		return errors.New("invalid Linux LAN staging directory")
	}
	root, err := os.OpenRoot(stageDir)
	if err != nil {
		return err
	}
	defer root.Close()
	scratch := factorynative.DistributionScratch{Root: root, Path: stageDir, FreeBytes: snap.state.FreeBytes, State: snap.state}
	if !snap.state.Empty {
		sources := snap.sources()
		scratch.Sources = &sources
	}
	return use(scratch)
}

func (b *LinuxBackend) Install(ctx context.Context, image imagebundle.Manifest, token string) (factorynative.DistributionReceipt, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var snap snapshot
	defer snap.close()
	if err := b.inspectLocked(ctx, &snap); err != nil {
		return factorynative.DistributionReceipt{}, err
	}
	preview := b.preview(&snap, image)
	if !preview.CanInstall {
		return factorynative.DistributionReceipt{}, errors.New(preview.Reason)
	}
	if preview.Action != "synced" {
		snap.prior.close()
		stageDir, err := b.stagePath(image, token)
		if err != nil {
			return factorynative.DistributionReceipt{}, err
		}
		if err := b.installStaged(ctx, &snap, image, stageDir); err != nil {
			return factorynative.DistributionReceipt{}, err
		}
		snap.files.close()
		if err := os.RemoveAll(stageDir); err != nil {
			return factorynative.DistributionReceipt{}, err
		}
		delete(b.staged, token)
	}
	data, _ := json.Marshal([]any{"cloudos/distribution-manifest/v1", image})
	hash := sha256.Sum256(data)
	receipt := factorynative.DistributionReceipt{SystemID: image.SystemID, ManifestHash: hex.EncodeToString(hash[:]), V0Digest: image.V0.SHA256, Bootable: true}
	if image.V1 != nil {
		head, _ := image.Release.Latest()
		receipt.V1Digest, receipt.ReleaseID, receipt.Revision = image.V1.SHA256, head.ID, head.Revision
	}
	return receipt, nil
}

func (b *LinuxBackend) installStaged(ctx context.Context, snap *snapshot, image imagebundle.Manifest, stageDir string) error {
	stage, err := os.OpenRoot(stageDir)
	if err != nil {
		return err
	}
	defer stage.Close()
	if snap.state.Empty {
		snap.base, err = snap.files.staged(ctx, stage, imagebundle.V0Filename, image.V0)
		if err != nil {
			return err
		}
	}
	base := snap.base.header
	rawSystem, _ := b.rawSystemID(image.SystemID)
	if base.SystemID != rawSystem || base.Revision != 1 {
		return linuxstore.ErrLineageConflict
	}
	release := linuxbundle.Release{SystemID: rawSystem, LineageID: base.LineageID, Revision: 1}
	slots := []slotView{snap.base}
	if image.V1 != nil {
		child, err := snap.files.staged(ctx, stage, imagebundle.V1Filename, *image.V1)
		if err != nil {
			return err
		}
		head, _ := image.Release.Latest()
		if child.header.SystemID != rawSystem || child.header.LineageID != base.LineageID || head.LineageID != base.LineageID || child.header.Revision != head.Revision {
			return linuxstore.ErrLineageConflict
		}
		release.Revision = head.Revision
		if !snap.state.Empty && head.Revision > 1 {
			release.ParentSHA256 = snap.row.BundleSHA256
		} else if head.Revision > 1 {
			release.ParentSHA256 = head.ParentID
		}
		slots = append(slots, child)
	}
	view, digest, err := rawBundle(release, slots...)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(b.PoolDir, 0700); err != nil {
		return err
	}
	root, err := os.OpenRoot(b.PoolDir)
	if err != nil {
		return err
	}
	defer root.Close()
	var cache *linuxstore.CachePool
	if b.CachePARTUUID != "" {
		cacheRoot, err := os.OpenRoot(b.CacheDir)
		if err != nil {
			return err
		}
		defer cacheRoot.Close()
		cache = &linuxstore.CachePool{
			Root:        cacheRoot,
			Dir:         b.CacheDir,
			PARTUUID:    b.CachePARTUUID,
			Available:   int64(min(b.CacheFreeBytes, math.MaxInt64)),
			PrepareSlot: b.ValidateSlot,
		}
	}
	poolBytes := int64(min(snap.pool, math.MaxInt64))
	var cacheRoot *os.Root
	if cache != nil {
		cacheRoot = cache.Root
	}
	if !snap.state.Empty {
		if _, err = linuxstore.ApplyIncrementalWithHistory(ctx, root, b.PoolDir, b.InstanceID, view, view.size, digest, poolBytes, cache, *image.Release); err == nil {
			_ = factorynative.RememberImportedLinuxFiles(root, cacheRoot, b.PoolPARTUUID, b.FSUUID, b.InstanceID, "v1")
		}
		return err
	}
	name := b.DefaultName
	if name == "" {
		name = rawSystem
	}
	var installed linuxstore.Row
	if image.V1 == nil {
		installed, err = linuxstore.ImportWithCache(ctx, root, b.PoolDir, b.PoolPARTUUID, b.FSUUID, name, view, view.size, digest, poolBytes, cache)
	} else {
		installed, err = linuxstore.ImportWithHistory(ctx, root, b.PoolDir, b.PoolPARTUUID, b.FSUUID, name, view, view.size, digest, poolBytes, cache, *image.Release)
	}
	if err == nil {
		b.InstanceID = installed.InstanceID
		_ = factorynative.RememberImportedLinuxFiles(root, cacheRoot, b.PoolPARTUUID, b.FSUUID, installed.InstanceID)
	}
	return err
}

func (b *LinuxBackend) Discard(_ context.Context, image imagebundle.Manifest, token string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.staged[token] == "" {
		return nil
	}
	dir, err := b.stagePath(image, token)
	if err != nil {
		return err
	}
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	delete(b.staged, token)
	return nil
}

func (b *LinuxBackend) Register(ctx context.Context, system string, source *imagerelease.History) error {
	state, err := b.Inspect(ctx)
	if err != nil {
		return err
	}
	if state.Release == nil || state.Draft || state.Pending || state.SystemID != system {
		return errors.New("no matching published Linux V1 to register")
	}
	if source != nil && !state.Release.Equal(*source) {
		return linuxstore.ErrLineageConflict
	}
	return nil
}
