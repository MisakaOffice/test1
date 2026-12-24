package linuxlan_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"clouddesktop/cloudos/core/internal/distchunk"
	"clouddesktop/cloudos/core/internal/factorynative"
	"clouddesktop/cloudos/core/internal/imagebundle"
	"clouddesktop/cloudos/core/internal/linuxbundle"
	"clouddesktop/cloudos/core/internal/linuxlan"
	"clouddesktop/cloudos/core/internal/linuxstore"
)

func seedBackendPool(t *testing.T, poolDir, part, fsid, sysID, lineage string, fill byte) linuxstore.Row {
	t.Helper()
	if err := os.MkdirAll(poolDir, 0700); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(poolDir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	tree := t.TempDir()
	payload := bytes.Repeat([]byte{fill}, 2*distchunk.MinChunkSize+1024)
	if err := os.WriteFile(filepath.Join(tree, "app.bin"), payload, 0644); err != nil {
		t.Fatal(err)
	}
	tarFile := filepath.Join(t.TempDir(), "root.tar")
	if err := linuxstore.PackTarRootTree(tree, tarFile); err != nil {
		t.Fatal(err)
	}
	rootBytes, err := os.ReadFile(tarFile)
	if err != nil {
		t.Fatal(err)
	}
	k := []byte("KERNEL-" + strings.Repeat("k", 1024))
	i := []byte("INITRD-" + strings.Repeat("i", 1024))
	var buf bytes.Buffer
	info, err := linuxbundle.Pack(t.Context(), &buf, linuxbundle.Raw, linuxbundle.Release{
		SystemID:  sysID,
		LineageID: lineage,
		Revision:  1,
	}, []linuxbundle.Input{
		{Slot: "V0", Kind: "kernel", Size: int64(len(k)), Reader: bytes.NewReader(k)},
		{Slot: "V0", Kind: "initrd", Size: int64(len(i)), Reader: bytes.NewReader(i)},
		{Slot: "V0", Kind: "root.ext4", Size: int64(len(rootBytes)), Reader: bytes.NewReader(rootBytes)},
	})
	if err != nil {
		t.Fatal(err)
	}
	row, err := linuxstore.Import(t.Context(), root, part, fsid, "Linux 系统", bytes.NewReader(buf.Bytes()), int64(buf.Len()), info.Digest, 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func TestLinuxBackendFullDeltaForkAndOSIsolation(t *testing.T) {
	ctx := t.Context()
	lineageA := strings.Repeat("a", 32)
	senderPool := t.TempDir()
	senderRow := seedBackendPool(t, senderPool, "11111111-1111-4111-8111-111111111111", "11111111-1111-4111-8111-222222222222", "debian-lab", lineageA, 0x33)

	// Bind personal data disk on sender: must never leak to receiver.
	sRoot, err := os.OpenRoot(senderPool)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := linuxstore.SetDataDisk(sRoot, senderRow.InstanceID, strings.Repeat("7", 32)); err != nil {
		sRoot.Close()
		t.Fatal(err)
	}
	sRoot.Close()

	sender := &linuxlan.LinuxBackend{
		PoolDir:      senderPool,
		ScratchDir:   t.TempDir(),
		PoolPARTUUID: "11111111-1111-4111-8111-111111111111",
		FSUUID:       "11111111-1111-4111-8111-222222222222",
		SystemID:     "debian-lab",
		InstanceID:   senderRow.InstanceID,
	}
	recvPool := t.TempDir()
	recv := &linuxlan.LinuxBackend{
		PoolDir:      recvPool,
		ScratchDir:   t.TempDir(),
		PoolPARTUUID: "22222222-2222-4222-8222-111111111111",
		FSUUID:       "22222222-2222-4222-8222-222222222222",
		SystemID:     "debian-lab",
		DefaultName:  "接收机 Debian",
	}

	// Windows manifest (non-linux domain SystemID) MUST be blocked!
	winPreview, err := recv.Preview(ctx, imagebundle.Manifest{Version: 1, SystemID: "win10-ltsc"})
	if err != nil || winPreview.CanInstall || winPreview.Action != "blocked" {
		t.Fatalf("expected Windows manifest to be blocked on Linux receiver, got %+v %v", winPreview, err)
	}

	// 1. Export V0 from sender and install onto blank receiver.
	var exportedManifest imagebundle.Manifest
	var exportedV0 []byte
	err = sender.Export(ctx, func(m imagebundle.Manifest, req imagebundle.ExportRequest) error {
		exportedManifest = m
		exportedV0 = make([]byte, req.V0.Size)
		_, rErr := req.V0.Reader.ReadAt(exportedV0, 0)
		return rErr
	})
	if err != nil {
		t.Fatal(err)
	}
	prev, err := recv.Preview(ctx, exportedManifest)
	if err != nil || !prev.CanInstall || prev.Action != "full" {
		t.Fatalf("expected full install preview, got %+v %v", prev, err)
	}
	if err := recv.Stage(ctx, exportedManifest, prev.Token, func(sc factorynative.DistributionScratch) error {
		return os.WriteFile(filepath.Join(sc.Path, imagebundle.V0Filename), exportedV0, 0600)
	}); err != nil {
		t.Fatal(err)
	}
	rcpt, err := recv.Install(ctx, exportedManifest, prev.Token)
	if err != nil || !rcpt.Bootable || recv.InstanceID == "" || recv.InstanceID == senderRow.InstanceID {
		t.Fatalf("Install V0 failed: %+v id=%s err=%v", rcpt, recv.InstanceID, err)
	}
	rRoot, err := os.OpenRoot(recvPool)
	if err != nil {
		t.Fatal(err)
	}
	defer rRoot.Close()
	rRow, err := linuxstore.Get(rRoot, recv.InstanceID)
	if err != nil || rRow.DataDiskID != "" || rRow.PoolPARTUUID != recv.PoolPARTUUID {
		t.Fatalf("receiver registration leaked state: %+v %v", rRow, err)
	}

	// 2. Publish V1 on sender, preview on receiver -> action == "v1-only", stage ONLY V1, install!
	sRoot2, _ := os.OpenRoot(senderPool)
	_, _ = linuxstore.BeginDraft(sRoot2, senderRow.InstanceID)
	if err := os.WriteFile(filepath.Join(senderPool, senderRow.InstanceID, "draft", "upper", "v1.txt"), []byte("v1-published"), 0644); err != nil {
		sRoot2.Close()
		t.Fatal(err)
	}
	if _, err := linuxstore.PublishDraft(ctx, sRoot2, senderPool, senderRow.InstanceID, linuxstore.TarRootMerger{}, 1<<30); err != nil {
		sRoot2.Close()
		t.Fatal(err)
	}
	sRoot2.Close()

	var v1Manifest imagebundle.Manifest
	var exportedV1 []byte
	if err := sender.Export(ctx, func(m imagebundle.Manifest, req imagebundle.ExportRequest) error {
		v1Manifest = m
		exportedV1 = make([]byte, req.V1.Size)
		_, rErr := req.V1.Reader.ReadAt(exportedV1, 0)
		return rErr
	}); err != nil {
		t.Fatal(err)
	}
	prevV1, err := recv.Preview(ctx, v1Manifest)
	if err != nil || !prevV1.CanInstall || prevV1.Action != "v1-only" {
		t.Fatalf("expected v1-only preview, got %+v %v", prevV1, err)
	}
	if err := recv.Stage(ctx, v1Manifest, prevV1.Token, func(sc factorynative.DistributionScratch) error {
		if sc.Sources == nil || sc.Sources.V0.SHA256 != v1Manifest.V0.SHA256 {
			t.Fatalf("expected local V0 source sealed for delta reuse, got %+v", sc.Sources)
		}
		return os.WriteFile(filepath.Join(sc.Path, imagebundle.V1Filename), exportedV1, 0600)
	}); err != nil {
		t.Fatal(err)
	}
	rcptV1, err := recv.Install(ctx, v1Manifest, prevV1.Token)
	if err != nil || !rcptV1.Bootable || rcptV1.Revision == 0 {
		t.Fatalf("Install V1 delta failed: %+v %v", rcptV1, err)
	}
	rRowAfter, err := linuxstore.Get(rRoot, recv.InstanceID)
	if err != nil || len(rRowAfter.Members) != 6 || rRowAfter.DefaultSlot != "v1" {
		t.Fatalf("receiver V1 state invalid: %+v %v", rRowAfter, err)
	}
}
