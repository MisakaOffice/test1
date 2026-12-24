package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"clouddesktop/cloudos/core/internal/distchunk"
	"clouddesktop/cloudos/core/internal/vhdx"
)

const (
	zeroOnlyBytes = 16 << 20
	mixedBytes    = 48 << 20
	randomBytes   = 16 << 20
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	ctx, stop := context.WithTimeout(context.Background(), 50*time.Second)
	defer stop()
	if len(os.Args) != 2 || (os.Args[1] != "zero" && os.Args[1] != "mixed") {
		return fmt.Errorf("expected fixed zero or mixed workload")
	}
	workload := os.Args[1]
	stage := filepath.Join("/mnt/qa-disk", workload)
	var mount syscall.Statfs_t
	if err := syscall.Statfs(filepath.Dir(stage), &mount); err != nil || mount.Type != 0x65735546 {
		return fmt.Errorf("expected the disposable NTFS FUSE mount: %v", err)
	}
	payloadBytes := zeroOnlyBytes
	if workload == "mixed" {
		payloadBytes = mixedBytes
	}
	data := make([]byte, payloadBytes)
	if workload == "mixed" {
		random := rand.NewChaCha8([32]byte{26, 12, 5})
		if _, err := random.Read(data[:randomBytes]); err != nil {
			return err
		}
	}
	input := distchunk.SectionSource{Name: distchunk.V0, Size: int64(len(data)), Reader: bytes.NewReader(data)}
	manifest, err := distchunk.BuildManifestContext(ctx, input)
	if err != nil {
		return err
	}
	plan, err := distchunk.PlanReceive(manifest, manifest.Root())
	if err != nil {
		return err
	}
	if plan.CandidateBytes != int64(payloadBytes) || plan.JournalBytes > 1<<20 {
		return fmt.Errorf("unexpected stage budget: %+v", plan)
	}
	origin, err := distchunk.NewSource(manifest, manifest.Root(), input)
	if err != nil {
		return err
	}
	receiver, err := distchunk.OpenReceiverContext(ctx, stage, manifest, manifest.Root())
	if err != nil {
		return err
	}
	defer receiver.Close()
	fetches := 0
	if err := receiver.Receive(ctx, func(ctx context.Context, hash distchunk.Hash) (io.ReadCloser, error) {
		fetches++
		return origin.ReadChunk(ctx, hash)
	}, nil); err != nil {
		return err
	}
	if err := receiver.Verify(ctx); err != nil {
		return err
	}
	path, ok := receiver.SectionPath(distchunk.V0)
	if !ok {
		return fmt.Errorf("candidate did not verify")
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	stat := info.Sys().(*syscall.Stat_t)
	progress := receiver.Progress()
	if !progress.Verified || progress.VerifiedBytes != int64(payloadBytes) || info.Size() != int64(payloadBytes) ||
		(workload == "zero" && (progress.ZeroBytes != int64(payloadBytes) || fetches != 0)) ||
		(workload == "mixed" && (progress.ZeroBytes < 28<<20 || fetches == 0)) {
		return fmt.Errorf("unexpected verified candidate: %+v", progress)
	}
	if err := receiver.Close(); err != nil {
		return err
	}
	link, err := vhdx.NewGUID()
	if err != nil {
		return err
	}
	version, err := os.OpenFile(filepath.Join(stage, "published.vhdx"), os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	options := vhdx.CreateOptions{VirtualDiskSize: 32 << 20, Parent: &vhdx.ParentSpec{DataWriteGUID: link, RelativePath: `.\base.vhdx`}}
	err = vhdx.WriteDifferencing(ctx, version, options, slices.Values([]uint64{1}), func(_ uint64, payload []byte) (bool, error) {
		payload[0] = 1
		return true, nil
	})
	closeErr := version.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	attributes := make(map[string]uint32)
	for _, name := range []string{path, version.Name()} {
		var raw [4]byte
		count, err := syscall.Getxattr(name, "system.ntfs_attrib", raw[:])
		flags := binary.LittleEndian.Uint32(raw[:])
		if err != nil || count != len(raw) || flags&(0x200|0x800|0x400|0x4000) != 0 {
			return fmt.Errorf("unbootable NTFS attributes for %s: flags=%#x count=%d error=%v", name, flags, count, err)
		}
		attributes[filepath.Base(name)] = flags
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]any{
		"nativeNTFSAttributes":  attributes,
		"candidateLogicalBytes": info.Size(), "candidateAllocatedBytes": stat.Blocks * 512,
		"candidateBudgetBytes": plan.CandidateBytes, "journalBudgetBytes": plan.JournalBytes,
		"sourceSHA256": manifest.Sections[0].Digest.String(), "fetchedBlocks": fetches, "progress": progress,
	})
}
