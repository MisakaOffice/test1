package linuxstore

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"clouddesktop/cloudos/core/internal/linuxbundle"
)

func TestPortableSplitPublishedUpdatesAfterRecompression(t *testing.T) {
	ctx := t.Context()
	source, base := seedLinuxInstance(t, t.TempDir(), "reference")
	defer source.Close()
	var bundle bytes.Buffer
	info, err := Export(ctx, source, base.InstanceID, linuxbundle.QCOW2, &bundle)
	if err != nil {
		t.Fatal(err)
	}
	sender, cache := incrementalPool(t, true)
	cache.PrepareSlot = func(context.Context, string, string, string) error { return nil }
	row, err := ImportWithCache(ctx, sender, sender.Name(), base.PoolPARTUUID, base.FSUUID, "split", bytes.NewReader(bundle.Bytes()), int64(bundle.Len()), info.Digest, 1<<20, cache)
	if err != nil {
		t.Fatal(err)
	}
	receiver, _ := incrementalPool(t, false)
	var id string
	for revision := uint64(1); revision <= 3; revision++ {
		if revision > 1 {
			if _, err := BeginDraftWithCache(ctx, sender, row.InstanceID, cache); err != nil {
				t.Fatal(err)
			}
			if err := cache.Root.WriteFile(filepath.Join("Linux-"+row.InstanceID, "draft", "upper", "revision"), []byte{byte(revision)}, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := PublishDraftWithCache(ctx, sender, sender.Name(), row.InstanceID, TarRootMerger{}, 1<<20, cache); err != nil {
				t.Fatal(err)
			}
		}
		file, err := os.CreateTemp(t.TempDir(), "*.cloudos.qcow2")
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		packed, err := ExportWithCache(ctx, sender, row.InstanceID, linuxbundle.QCOW2, linuxbundle.StagedExport{File: file}, cache)
		if err != nil {
			t.Fatal(err)
		}
		stat, err := file.Stat()
		if err != nil {
			t.Fatal(err)
		}
		if revision == 1 {
			first, err := Import(ctx, receiver, base.PoolPARTUUID, base.FSUUID, "standalone", file, stat.Size(), packed.Digest, 1<<20)
			if err != nil {
				t.Fatal(err)
			}
			id = first.InstanceID
			continue
		}
		if err := CheckIncrementalParent(receiver, id, packed.Manifest); err != nil {
			t.Fatalf("r%d preview: %v", revision, err)
		}
		updated, err := ApplyIncremental(ctx, receiver, id, file, stat.Size(), packed.Digest, 1<<20)
		if err != nil || updated.Revision != revision {
			t.Fatalf("r%d apply: %v", revision, err)
		}
	}
}

func TestPortableQCOW2RoundTripWhitelistAndIncrementalUpdate(t *testing.T) {
	senderDir := t.TempDir()
	senderRoot, senderRow := seedLinuxInstance(t, senderDir, "Sender Debian")
	defer senderRoot.Close()

	// Bind a personal data disk and add a persistent working layer on sender: neither may leak into Export!
	const senderDataDisk = "11111111222222223333333344444444"
	if _, err := SetDataDisk(senderRoot, senderRow.InstanceID, senderDataDisk); err != nil {
		t.Fatal(err)
	}
	persistUpper := filepath.Join(senderDir, senderRow.InstanceID, "persistent", "v0", "upper")
	if err := os.MkdirAll(persistUpper, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(persistUpper, "secret-session.txt"), []byte("do-not-export"), 0600); err != nil {
		t.Fatal(err)
	}

	// Active draft must block Export!
	if _, err := BeginDraft(senderRoot, senderRow.InstanceID); err != nil {
		t.Fatal(err)
	}
	var blockedBuf bytes.Buffer
	if _, err := Export(t.Context(), senderRoot, senderRow.InstanceID, linuxbundle.QCOW2, &blockedBuf); !errors.Is(err, ErrDraftActive) {
		t.Fatalf("expected ErrDraftActive on Export, got %v", err)
	}
	if _, err := DiscardDraft(senderRoot, senderRow.InstanceID); err != nil {
		t.Fatal(err)
	}

	// 1. Export V0 QCOW2 and import onto an empty receiver machine (different PARTUUID & FSUUID).
	var qcowV0 bytes.Buffer
	exportV0Info, err := Export(t.Context(), senderRoot, senderRow.InstanceID, linuxbundle.QCOW2, &qcowV0)
	if err != nil {
		t.Fatalf("Export V0 QCOW2 failed: %v", err)
	}
	receiverDir := t.TempDir()
	receiverRoot, err := os.OpenRoot(receiverDir)
	if err != nil {
		t.Fatal(err)
	}
	defer receiverRoot.Close()
	const recvPart = "99999999-aaaa-4bbb-8ccc-111111111111"
	const recvFS = "99999999-aaaa-4bbb-8ccc-222222222222"
	recvRow, err := Import(t.Context(), receiverRoot, recvPart, recvFS, "Receiver Debian", bytes.NewReader(qcowV0.Bytes()), int64(qcowV0.Len()), exportV0Info.Digest, 1<<30)
	if err != nil {
		t.Fatalf("Import exported V0 QCOW2 failed: %v", err)
	}
	if recvRow.InstanceID == senderRow.InstanceID || recvRow.DataDiskID != "" || recvRow.PoolPARTUUID != recvPart || recvRow.FSUUID != recvFS {
		t.Fatalf("receiver registration leaked sender local state: %+v", recvRow)
	}
	if layers, err := InspectLayers(receiverRoot, recvRow.InstanceID); err != nil || layers.HasPersistentLayer || layers.Draft != nil {
		t.Fatalf("receiver leaked working layer or draft: %+v %v", layers, err)
	}

	// Bind receiver's own personal data disk so we confirm incremental update preserves it.
	const recvDataDisk = "aaaaaaaabbbbbbbbccccccccdddddddd"
	if _, err := SetDataDisk(receiverRoot, recvRow.InstanceID, recvDataDisk); err != nil {
		t.Fatal(err)
	}

	// 2. Publish V1 (r2) on sender via draft, export V0+V1 QCOW2, and ApplyIncremental on receiver!
	if _, err := BeginDraft(senderRoot, senderRow.InstanceID); err != nil {
		t.Fatal(err)
	}
	draftUpper := filepath.Join(senderDir, senderRow.InstanceID, "draft", "upper")
	if err := os.MkdirAll(filepath.Join(draftUpper, "etc"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(draftUpper, "etc", "release-v1.conf"), []byte("r2=true\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := PublishDraft(t.Context(), senderRoot, senderDir, senderRow.InstanceID, TarRootMerger{}, 1<<30); err != nil {
		t.Fatal(err)
	}

	var qcowV1 bytes.Buffer
	exportV1Info, err := Export(t.Context(), senderRoot, senderRow.InstanceID, linuxbundle.QCOW2, &qcowV1)
	if err != nil {
		t.Fatalf("Export V1 QCOW2 failed: %v", err)
	}

	updatedRecv, err := ApplyIncremental(t.Context(), receiverRoot, recvRow.InstanceID, bytes.NewReader(qcowV1.Bytes()), int64(qcowV1.Len()), exportV1Info.Digest, 1<<30)
	if err != nil {
		t.Fatalf("ApplyIncremental failed: %v", err)
	}
	if updatedRecv.InstanceID != recvRow.InstanceID || updatedRecv.Revision != 2 || updatedRecv.DefaultSlot != "v1" || len(updatedRecv.Members) != 6 || updatedRecv.DataDiskID != recvDataDisk || updatedRecv.PoolPARTUUID != recvPart {
		t.Fatalf("unexpected receiver row after incremental update: %+v", updatedRecv)
	}

	// Re-applying same revision r2 MUST be rejected as conflict/up-to-date!
	if _, err := ApplyIncremental(t.Context(), receiverRoot, recvRow.InstanceID, bytes.NewReader(qcowV1.Bytes()), int64(qcowV1.Len()), exportV1Info.Digest, 1<<30); !errors.Is(err, ErrLineageConflict) {
		t.Fatalf("expected ErrLineageConflict on same revision replay, got %v", err)
	}

	// 3. Forked lineage bundle MUST be rejected!
	var forkedBuf bytes.Buffer
	var forkInputs []linuxbundle.Input
	for _, slot := range []string{"V0", "V1"} {
		for idx, kind := range []string{"kernel", "initrd", "root.ext4"} {
			body := []byte(strings.Repeat(slot+kind, 64))
			if slot == "V0" {
				raw, readErr := os.ReadFile(filepath.Join(senderDir, senderRow.InstanceID, "v0", kind))
				if readErr != nil {
					t.Fatal(readErr)
				}
				body = raw
				_ = idx
			}
			forkInputs = append(forkInputs, linuxbundle.Input{Slot: slot, Kind: kind, Size: int64(len(body)), Reader: bytes.NewReader(body)})
		}
	}
	forkInfo, err := linuxbundle.Pack(t.Context(), &forkedBuf, linuxbundle.QCOW2, linuxbundle.Release{
		SystemID:     "debian-desktop",
		LineageID:    strings.Repeat("f", 32), // Different lineage!
		Revision:     3,
		ParentSHA256: strings.Repeat("e", 64),
	}, forkInputs)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyIncremental(t.Context(), receiverRoot, recvRow.InstanceID, bytes.NewReader(forkedBuf.Bytes()), int64(forkedBuf.Len()), forkInfo.Digest, 1<<30); !errors.Is(err, ErrLineageConflict) {
		t.Fatalf("expected ErrLineageConflict on forked lineage, got %v", err)
	}

	for _, revision := range []uint64{3, 4} {
		if _, err := BeginDraft(senderRoot, senderRow.InstanceID); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(draftUpper, "version"), []byte{byte(revision)}, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := PublishDraft(t.Context(), senderRoot, senderDir, senderRow.InstanceID, TarRootMerger{}, 1<<30); err != nil {
			t.Fatal(err)
		}
		var packed bytes.Buffer
		info, err := Export(t.Context(), senderRoot, senderRow.InstanceID, linuxbundle.QCOW2, &packed)
		if err != nil {
			t.Fatal(err)
		}
		source := bytes.NewReader(packed.Bytes())
		updated, err := ApplyIncremental(t.Context(), receiverRoot, recvRow.InstanceID, source, source.Size(), info.Digest, 1<<30)
		if err != nil || updated.Revision != revision || updated.DataDiskID != recvDataDisk {
			t.Fatalf("compressed export r%d: %+v, %v", revision, updated, err)
		}
	}
}
