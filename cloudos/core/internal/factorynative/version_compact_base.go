package factorynative

import (
	"context"
	"errors"
	"fmt"

	"clouddesktop/cloudos/core/internal/baseline"
	"clouddesktop/cloudos/core/internal/vhdx"
)

// compactSpaceReserve is the free space that must remain on WINCACHE after
// the compacted V0 has been staged next to the fixed original.
const compactSpaceReserve = 1 << 30

// compactBlockKept reports whether a fixed V0 block must be copied into the
// compacted dynamic V0. Blocks that are entirely zero, or that lie entirely
// inside the Windows NTFS volume and are entirely free in its $Bitmap, read
// back as zero from the sparse copy and are dropped.
func compactBlockKept(data []byte, offset uint64, proof *ntfsDiscardProof) bool {
	if len(data) == 0 {
		return false
	}
	if proof.free(offset, uint64(len(data))) {
		return false
	}
	return !allBytes(data, 0)
}

// compactCandidateBlocks returns the payload blocks of a fixed base that the
// NTFS free-space proof cannot rule out. It reads no payload, so it is a cheap
// upper bound of the blocks the compacted copy keeps; all-zero candidates are
// still dropped while writing.
func compactCandidateBlocks(image *diskImage, proof *ntfsDiscardProof) (compositionBlocks, error) {
	if image == nil || image.parent != nil || !image.fixed {
		return nil, errors.New("V0 compaction requires a fixed parentless VHDX")
	}
	total := (image.size + image.block - 1) / image.block
	candidates := make(compositionBlocks, (total+63)/64)
	for index := range total {
		offset := index * image.block
		if !proof.free(offset, min(image.block, image.size-offset)) {
			candidates[index/64] |= 1 << (index % 64)
		}
	}
	return candidates, nil
}

// compactCreateOptions reproduces the fixed base identity for the compacted
// copy: same geometry, virtual disk ID and DataWriteGuid, so every existing
// child keeps resolving to it. FileWriteGuid stays zero and is regenerated.
func compactCreateOptions(info *vhdx.Info) vhdx.CreateOptions {
	return vhdx.CreateOptions{VirtualDiskSize: info.VirtualDiskSize, BlockSize: info.BlockSize,
		LogicalSectorSize: info.LogicalSectorSize, PhysicalSectorSize: info.PhysicalSectorSize,
		VirtualDiskID: info.VirtualDiskID, DataWriteGUID: info.DataWriteGUID}
}

// compactEstimate returns how many bytes the fixed file would shrink by when
// only keptBlocks payload blocks survive, or 0 when it would not shrink.
func compactEstimate(info *vhdx.Info, keptBlocks uint64) uint64 {
	if info == nil || info.HasParent || !info.LeaveBlocksAllocated {
		return 0
	}
	size, err := vhdx.DynamicSize(compactCreateOptions(info), keptBlocks)
	if err != nil || size >= uint64(info.FileSize) {
		return 0
	}
	return uint64(info.FileSize) - size
}

// checkCompactIdentity confirms that the compacted copy is a sparse base with
// exactly the geometry and identity of the fixed original.
func checkCompactIdentity(old, next *vhdx.Info) error {
	if next.HasParent || next.Parent != nil || !next.IsDynamicBase() || next.HasPendingLog() ||
		next.VirtualDiskSize != old.VirtualDiskSize || next.BlockSize != old.BlockSize ||
		next.LogicalSectorSize != old.LogicalSectorSize || next.PhysicalSectorSize != old.PhysicalSectorSize ||
		next.VirtualDiskID != old.VirtualDiskID || next.DataWriteGUID != old.DataWriteGUID {
		return errors.New("compacted V0 geometry or identity differs from the fixed V0")
	}
	if next.FileWriteGUID == old.FileWriteGUID || next.FileWriteGUID.IsZero() {
		return errors.New("compacted V0 must carry a fresh FileWriteGuid")
	}
	return nil
}

// compareCompactBase verifies the effective view of the compacted copy against
// the fixed original block by block: present blocks must be byte-identical and
// absent blocks must have been droppable (all zero or provably free).
func compareCompactBase(ctx context.Context, old, next *diskImage, proof *ntfsDiscardProof) error {
	if old == nil || next == nil || old.parent != nil || next.parent != nil || !old.fixed || next.fixed ||
		old.size != next.size || old.block != next.block || old.sector != next.sector {
		return errors.New("compaction comparison requires a fixed and a dynamic base of identical geometry")
	}
	total := (old.size + old.block - 1) / old.block
	before, after := make([]byte, old.block), make([]byte, old.block)
	for index := range total {
		if err := ctx.Err(); err != nil {
			return err
		}
		offset := index * old.block
		length := min(old.block, old.size-offset)
		source := before[:length]
		if err := readAt(old, source, offset); err != nil {
			return fmt.Errorf("read fixed V0 block %d: %w", index, err)
		}
		switch state := next.bat[index+index/next.ratio] & 7; state {
		case vhdx.PayloadBlockNotPresent:
			if compactBlockKept(source, offset, proof) {
				return fmt.Errorf("compacted V0 dropped block %d that holds data", index)
			}
		case vhdx.PayloadBlockFullyPresent:
			target := after[:length]
			if err := readAt(next, target, offset); err != nil {
				return fmt.Errorf("read compacted V0 block %d: %w", index, err)
			}
			if string(source) != string(target) {
				return fmt.Errorf("compacted V0 block %d differs from the fixed V0", index)
			}
		default:
			return fmt.Errorf("compacted V0 block %d has unexpected BAT state %d", index, state)
		}
	}
	return ctx.Err()
}

func isCompactAction(action baseline.Action) bool {
	return action == baseline.CompactBase || action == baseline.RollbackCompactBase
}

// compactRecoveryPlan tells the recovery flow how to finish or undo an
// interrupted V0 compaction or compaction rollback from the observed files.
type compactRecoveryPlan struct {
	resume      bool
	renameFrom  string
	removeStage bool
}

// planCompactRecovery decides from the files present in P4 Boot whether the
// pending compaction (or its rollback) already replaced base.vhdx and must be
// finished, or never did and must be aborted. digest is only invoked for the
// single file whose content decides the outcome. retiredName is the file
// holding the fixed original: the transaction's own retired file for a
// compaction, or the earlier compaction's retired file for a rollback.
func planCompactRecovery(tx baseline.Transaction, retiredName string, present map[string]bool, digest func(string) ([32]byte, error)) (compactRecoveryPlan, error) {
	plan := tx.Plan
	stage := tx.StageName()
	if !isCompactAction(plan.Action) || plan.BaseDigest == [32]byte{} || plan.ImageDigest == [32]byte{} || plan.BaseDigest == plan.ImageDigest || retiredName == "" {
		return compactRecoveryPlan{}, baseline.ErrPending
	}
	unsafe := errors.New("P4 files do not match any safe state of the pending V0 compaction; preserve every VHDX and recover offline")
	compaction := plan.Action == baseline.CompactBase
	if present[baseName] {
		actual, err := digest(baseName)
		if err != nil {
			return compactRecoveryPlan{}, err
		}
		switch actual {
		case plan.ImageDigest:
			if compaction && (!present[retiredName] || present[stage]) || !compaction && present[retiredName] {
				return compactRecoveryPlan{}, unsafe
			}
			return compactRecoveryPlan{resume: true, removeStage: !compaction && present[stage]}, nil
		case plan.BaseDigest:
			if compaction && present[retiredName] || !compaction && (!present[retiredName] || present[stage]) {
				return compactRecoveryPlan{}, unsafe
			}
			return compactRecoveryPlan{removeStage: compaction && present[stage]}, nil
		}
		return compactRecoveryPlan{}, unsafe
	}
	if !present[stage] || !present[retiredName] {
		return compactRecoveryPlan{}, unsafe
	}
	source := stage
	if !compaction {
		source = retiredName
	}
	actual, err := digest(source)
	if err != nil {
		return compactRecoveryPlan{}, err
	}
	if actual != plan.ImageDigest {
		return compactRecoveryPlan{}, unsafe
	}
	return compactRecoveryPlan{resume: true, renameFrom: source, removeStage: !compaction}, nil
}

// compactBaseChildren lists the registered files that are direct children of
// V0 and therefore must still resolve to the compacted copy by linkage.
func compactBaseChildren(catalog baseline.Catalog) []string {
	names := []string{blankName}
	for _, versions := range [][]baseline.Version{catalog.Versions, catalog.Detached} {
		for _, version := range versions {
			if version.ID != 0 && version.Parent == 0 {
				names = append(names, version.ID.ImageName())
			}
		}
	}
	if catalog.Active != nil && catalog.Active.Parent == 0 {
		names = append(names, activeName)
	}
	if leaf := catalog.DraftPath(); leaf != "" && leaf != activeName && catalog.Draft.Parent == 0 {
		names = append(names, leaf)
	}
	return names
}
