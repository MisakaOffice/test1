package linuxstore

import (
	"context"
	"fmt"
	"io"
	"os"
	"path"

	"clouddesktop/cloudos/core/internal/linuxbundle"
)

// Export packs ONLY the verified published slots (V0, and V1 if published) into a portable
// raw or QCOW2 Linux bundle. It refuses when an active draft or pending transaction exists,
// and strictly excludes working layers, drafts, personal data disks, and local host bindings.
func Export(ctx context.Context, root *os.Root, id string, format linuxbundle.Format, out io.Writer) (linuxbundle.Info, error) {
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
	if entry.Draft != nil {
		return linuxbundle.Info{}, ErrDraftActive
	}
	if err := verifySlotIntegrity(ctx, root, id, "v0", entry.Manifest.Members); err != nil {
		return linuxbundle.Info{}, err
	}
	if len(entry.Manifest.Members) == 6 {
		if err := verifySlotIntegrity(ctx, root, id, "v1", entry.Manifest.Members); err != nil {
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
		f, err := root.Open(path.Join(id, slotDir, member.Kind))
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

func CheckIncrementalParent(root *os.Root, id string, incoming linuxbundle.Manifest) error {
	if err := requireNoPendingTx(root, id); err != nil {
		return err
	}
	current, err := loadReceipt(root, id)
	if err != nil {
		return err
	}
	if current.Draft != nil {
		return ErrDraftActive
	}
	return checkIncrementalParent(current, incoming)
}

func checkIncrementalParent(current receipt, incoming linuxbundle.Manifest) error {
	if len(incoming.Members) != 6 {
		return ErrLineageConflict
	}
	if matchesPortableParent(current.Manifest, incoming) || current.Source != nil && matchesPortableParent(*current.Source, incoming) {
		return nil
	}
	return fmt.Errorf("%w：移动盘更新需要同一根还原点和当前修订的直接后继版本", ErrLineageConflict)
}

func matchesPortableParent(parent, incoming linuxbundle.Manifest) bool {
	if linuxbundle.CheckSuccessor(parent, incoming) == nil {
		return true
	}
	parent.Members = append([]linuxbundle.Member(nil), parent.Members...)
	for _, start := range []int{3, 1, 0} {
		changed := false
		for index := start; index < len(parent.Members); index++ {
			member := &parent.Members[index]
			if member.Codec != "none" {
				member.Codec, member.Stored = "none", member.Size
				changed = true
			}
		}
		if changed && linuxbundle.CheckSuccessor(parent, incoming) == nil {
			return true
		}
	}
	return false
}

// ApplyIncremental updates an existing Linux instance in-place from a verified same-lineage
// portable bundle carrying a newer V1 revision. It rejects mismatched OS/system, diverged
// lineages, mutated V0 members, older/equal revisions, active drafts, and insufficient space,
// while preserving local instance ID, host registration, and any bound personal data disk.
func ApplyIncremental(ctx context.Context, root *os.Root, id string, source io.ReaderAt, size int64, approved [32]byte, available int64) (Row, error) {
	return ApplyIncrementalWithCache(ctx, root, "", id, source, size, approved, available, nil)
}
