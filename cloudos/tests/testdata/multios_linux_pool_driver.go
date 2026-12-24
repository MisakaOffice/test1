//go:build ignore

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"clouddesktop/cloudos/core/internal/datadisk"
	"clouddesktop/cloudos/core/internal/linuxbundle"
	"clouddesktop/cloudos/core/internal/linuxstore"
)

type qaState struct {
	PartUUID     string `json:"partUuid"`
	FSUUID       string `json:"fsUuid"`
	InstA        string `json:"instA"`
	InstB        string `json:"instB"`
	DataDiskID   string `json:"dataDiskId"`
	V0RootSHA256 string `json:"v0RootSha256"`
	V1RootSHA256 string `json:"v1RootSha256,omitempty"`
}

func sha256File(p string) (string, int64, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", 0, err
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), info.Size(), nil
}

func packV0Bundle(ctx context.Context, outPath, sysID, lineageID, kernelPath, initrdPath, rootPath string) (linuxbundle.Info, error) {
	kf, err := os.Open(kernelPath)
	if err != nil {
		return linuxbundle.Info{}, err
	}
	defer kf.Close()
	ki, err := kf.Stat()
	if err != nil {
		return linuxbundle.Info{}, err
	}
	inf, err := os.Open(initrdPath)
	if err != nil {
		return linuxbundle.Info{}, err
	}
	defer inf.Close()
	ini, err := inf.Stat()
	if err != nil {
		return linuxbundle.Info{}, err
	}
	rf, err := os.Open(rootPath)
	if err != nil {
		return linuxbundle.Info{}, err
	}
	defer rf.Close()
	ri, err := rf.Stat()
	if err != nil {
		return linuxbundle.Info{}, err
	}
	out, err := os.OpenFile(outPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return linuxbundle.Info{}, err
	}
	defer out.Close()
	rel := linuxbundle.Release{
		SystemID:  sysID,
		LineageID: lineageID,
		Revision:  1,
	}
	return linuxbundle.Pack(ctx, out, linuxbundle.QCOW2, rel, []linuxbundle.Input{
		{Slot: "V0", Kind: "kernel", Size: ki.Size(), Reader: kf},
		{Slot: "V0", Kind: "initrd", Size: ini.Size(), Reader: inf},
		{Slot: "V0", Kind: "root.ext4", Size: ri.Size(), Reader: rf},
	})
}

func importBundleFile(ctx context.Context, root *os.Root, part, fs, name, bundlePath string, digest [32]byte) (linuxstore.Row, error) {
	f, err := os.Open(bundlePath)
	if err != nil {
		return linuxstore.Row{}, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return linuxstore.Row{}, err
	}
	return linuxstore.Import(ctx, root, part, fs, name, f, st.Size(), digest, 2<<30)
}

func dataStore(poolMount string) datadisk.Store {
	return datadisk.Store{
		RegistryDir:  filepath.Join(poolMount, "etc/tci/datadisks"),
		LinuxDataDir: filepath.Join(poolMount, "cloudos-userdata"),
		ReserveBytes: 16 << 20,
	}
}

func main() {
	ctx := context.Background()
	if len(os.Args) < 3 {
		fmt.Fprintln(os.Stderr, "usage: multios_linux_pool_driver <cmd> <poolMount> ...")
		os.Exit(2)
	}
	cmd := os.Args[1]
	poolMount := os.Args[2]
	linuxDir := filepath.Join(poolMount, "cloudos-linux")
	if err := os.MkdirAll(linuxDir, 0700); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := os.Chmod(linuxDir, 0700); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	stateFile := filepath.Join(poolMount, "qa-state.json")

	switch cmd {
	case "seed":
		if len(os.Args) != 9 {
			fmt.Fprintln(os.Stderr, "seed requires: <poolMount> <partUUID> <fsUUID> <kernel> <initrd> <rootA> <rootB>")
			os.Exit(2)
		}
		partUUID, fsUUID := os.Args[3], os.Args[4]
		kernelPath, initrdPath, rootAPath, rootBPath := os.Args[5], os.Args[6], os.Args[7], os.Args[8]

		bundleA := filepath.Join(poolMount, "seed-a.cloudos.qcow2")
		bundleB := filepath.Join(poolMount, "seed-b.cloudos.qcow2")
		defer os.Remove(bundleA)
		defer os.Remove(bundleB)

		infoA, err := packV0Bundle(ctx, bundleA, "11111111111111111111111111111111", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", kernelPath, initrdPath, rootAPath)
		if err != nil {
			fmt.Fprintln(os.Stderr, "pack A:", err)
			os.Exit(1)
		}
		infoB, err := packV0Bundle(ctx, bundleB, "22222222222222222222222222222222", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", kernelPath, initrdPath, rootBPath)
		if err != nil {
			fmt.Fprintln(os.Stderr, "pack B:", err)
			os.Exit(1)
		}

		storeRoot, err := os.OpenRoot(linuxDir)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		defer storeRoot.Close()

		rowA, err := importBundleFile(ctx, storeRoot, partUUID, fsUUID, "Debian-QA-A", bundleA, infoA.Digest)
		if err != nil {
			fmt.Fprintln(os.Stderr, "import A:", err)
			os.Exit(1)
		}
		rowB, err := importBundleFile(ctx, storeRoot, partUUID, fsUUID, "Ubuntu-QA-B", bundleB, infoB.Digest)
		if err != nil {
			fmt.Fprintln(os.Stderr, "import B:", err)
			os.Exit(1)
		}

		ds := dataStore(poolMount)
		disk, err := ds.Create(ctx, "PersonalDocs", "linux", 64<<20, 384<<20)
		if err != nil {
			fmt.Fprintln(os.Stderr, "create datadisk:", err)
			os.Exit(1)
		}
		if err := os.Chmod(filepath.Join(poolMount, "cloudos-userdata"), 0700); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}

		// Verify cross-OS binding refusal (Windows instance must never bind Linux ext4 personal disk).
		if _, err := ds.Bind(disk.DiskID, rowA.InstanceID, "windows", func(string) error { return nil }); !errors.Is(err, datadisk.ErrCrossOSShare) {
			fmt.Fprintf(os.Stderr, "expected ErrCrossOSShare, got %v\n", err)
			os.Exit(1)
		}
		// Bind personal data disk exclusively to instA.
		if _, err := ds.Bind(disk.DiskID, rowA.InstanceID, "linux", func(bound string) error {
			_, err := linuxstore.SetDataDisk(storeRoot, rowA.InstanceID, bound)
			return err
		}); err != nil {
			fmt.Fprintln(os.Stderr, "bind datadisk:", err)
			os.Exit(1)
		}
		// Verify double-bind refusal to instB.
		if _, err := ds.Bind(disk.DiskID, rowB.InstanceID, "linux", func(string) error { return nil }); !errors.Is(err, datadisk.ErrAlreadyBound) {
			fmt.Fprintf(os.Stderr, "expected ErrAlreadyBound, got %v\n", err)
			os.Exit(1)
		}

		// Begin and arm one-shot draft boot on instA.
		if _, err := linuxstore.BeginDraft(storeRoot, rowA.InstanceID); err != nil {
			fmt.Fprintln(os.Stderr, "begin draft:", err)
			os.Exit(1)
		}
		if err := linuxstore.ArmDraftBoot(storeRoot, rowA.InstanceID); err != nil {
			fmt.Fprintln(os.Stderr, "arm draft:", err)
			os.Exit(1)
		}

		v0Digest, _, err := sha256File(filepath.Join(linuxDir, rowA.InstanceID, "v0", "root.ext4"))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		st := qaState{
			PartUUID:     partUUID,
			FSUUID:       fsUUID,
			InstA:        rowA.InstanceID,
			InstB:        rowB.InstanceID,
			DataDiskID:   disk.DiskID,
			V0RootSHA256: v0Digest,
		}
		raw, _ := json.MarshalIndent(st, "", "  ")
		if err := os.WriteFile(stateFile, raw, 0600); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Printf("DRIVER_SEED_OK instA=%s instB=%s dataDisk=%s v0sha=%s\n", st.InstA, st.InstB, st.DataDiskID, st.V0RootSHA256)

	case "publish-v1":
		if len(os.Args) != 5 {
			fmt.Fprintln(os.Stderr, "publish-v1 requires: <poolMount> <v1Kernel> <v1Initrd>")
			os.Exit(2)
		}
		v1Kernel, v1Initrd := os.Args[3], os.Args[4]
		var st qaState
		rawState, err := os.ReadFile(stateFile)
		if err != nil || json.Unmarshal(rawState, &st) != nil {
			fmt.Fprintln(os.Stderr, "read state failed:", err)
			os.Exit(1)
		}

		// Verify one-shot armed marker was consumed and persistent/v0 was untouched.
		if _, err := os.Lstat(filepath.Join(linuxDir, st.InstA, "draft", "armed")); !errors.Is(err, os.ErrNotExist) {
			fmt.Fprintln(os.Stderr, "draft/armed marker was not consumed")
			os.Exit(1)
		}
		if _, err := os.Lstat(filepath.Join(linuxDir, st.InstA, "persistent", "v0", "upper")); !errors.Is(err, os.ErrNotExist) {
			fmt.Fprintln(os.Stderr, "draft leaked into persistent/v0/upper")
			os.Exit(1)
		}

		storeRoot, err := os.OpenRoot(linuxDir)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		defer storeRoot.Close()

		// 1. Verify atomic kernel/initrd mismatch refusal when only kernel is staged without initrd.
		stageBootDir := filepath.Join(linuxDir, st.InstA, "draft", "upper", ".cloudos-boot-update")
		if err := os.MkdirAll(stageBootDir, 0700); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		kBytes, err := os.ReadFile(v1Kernel)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if err := os.WriteFile(filepath.Join(stageBootDir, "kernel"), kBytes, 0600); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if _, err := linuxstore.PublishDraft(ctx, storeRoot, linuxDir, st.InstA, linuxstore.DefaultMerger(), 1<<30); !errors.Is(err, linuxstore.ErrAtomicBootMismatch) {
			fmt.Fprintf(os.Stderr, "expected ErrAtomicBootMismatch for kernel-only update, got %v\n", err)
			os.Exit(1)
		}

		// 2. Stage matching initrd and publish atomic (kernel, initrd, root.ext4) via real LoopExt4Merger.
		inBytes, err := os.ReadFile(v1Initrd)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if err := os.WriteFile(filepath.Join(stageBootDir, "initrd"), inBytes, 0600); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		published, err := linuxstore.PublishDraft(ctx, storeRoot, linuxDir, st.InstA, linuxstore.DefaultMerger(), 1<<30)
		if err != nil {
			fmt.Fprintln(os.Stderr, "PublishDraft failed:", err)
			os.Exit(1)
		}
		if published.Revision != 2 || published.DefaultSlot != "v1" || len(published.Members) != 6 || published.DataDiskID != st.DataDiskID {
			fmt.Fprintf(os.Stderr, "unexpected published row: %+v\n", published)
			os.Exit(1)
		}

		// Verify V0 root.ext4 is byte-for-byte unchanged.
		v0After, _, err := sha256File(filepath.Join(linuxDir, st.InstA, "v0", "root.ext4"))
		if err != nil || v0After != st.V0RootSHA256 {
			fmt.Fprintf(os.Stderr, "V0 root mutated! before=%s after=%s err=%v\n", st.V0RootSHA256, v0After, err)
			os.Exit(1)
		}
		v1Digest, _, err := sha256File(filepath.Join(linuxDir, st.InstA, "v1", "root.ext4"))
		if err != nil || v1Digest == st.V0RootSHA256 {
			fmt.Fprintf(os.Stderr, "expected merged V1 root digest to differ from V0: %s err=%v\n", v1Digest, err)
			os.Exit(1)
		}

		// 3. Export portable QCOW2 and verify whitelist + incremental apply onto a V0 receiver clone.
		var portableBuf bytes.Buffer
		exportInfo, err := linuxstore.Export(ctx, storeRoot, st.InstA, linuxbundle.QCOW2, &portableBuf)
		if err != nil {
			fmt.Fprintln(os.Stderr, "Export portable QCOW2 failed:", err)
			os.Exit(1)
		}
		if len(exportInfo.Manifest.Members) != 6 || exportInfo.Manifest.Release.Revision != 2 {
			fmt.Fprintf(os.Stderr, "unexpected exported manifest: %+v\n", exportInfo.Manifest)
			os.Exit(1)
		}
		// Seed a V0-only receiver in a scratch store and apply the exported r2 bundle incrementally.
		receiverDir, err := os.MkdirTemp(poolMount, "incremental-rx-")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		defer os.RemoveAll(receiverDir)
		rxBundle := filepath.Join(receiverDir, "v0.qcow2")
		v0Info, err := packV0Bundle(
			ctx,
			rxBundle,
			"11111111111111111111111111111111",
			"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			filepath.Join(linuxDir, st.InstA, "v0", "kernel"),
			filepath.Join(linuxDir, st.InstA, "v0", "initrd"),
			filepath.Join(linuxDir, st.InstA, "v0", "root.ext4"),
		)
		if err != nil {
			fmt.Fprintln(os.Stderr, "pack rx v0:", err)
			os.Exit(1)
		}
		rxRoot, err := os.OpenRoot(receiverDir)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		rxRow, err := importBundleFile(ctx, rxRoot, st.PartUUID, st.FSUUID, "Receiver-Clone", rxBundle, v0Info.Digest)
		if err != nil {
			rxRoot.Close()
			fmt.Fprintln(os.Stderr, "import rx v0:", err)
			os.Exit(1)
		}
		const rxBoundDisk = "cccccccccccccccccccccccccccccccc"
		if _, err := linuxstore.SetDataDisk(rxRoot, rxRow.InstanceID, rxBoundDisk); err != nil {
			rxRoot.Close()
			fmt.Fprintln(os.Stderr, "set rx datadisk:", err)
			os.Exit(1)
		}
		portableReader := bytes.NewReader(portableBuf.Bytes())
		updatedRx, err := linuxstore.ApplyIncremental(ctx, rxRoot, rxRow.InstanceID, portableReader, int64(portableBuf.Len()), exportInfo.Digest, 1<<30)
		rxRoot.Close()
		if err != nil {
			fmt.Fprintln(os.Stderr, "ApplyIncremental failed:", err)
			os.Exit(1)
		}
		if updatedRx.InstanceID != rxRow.InstanceID || updatedRx.Revision != 2 || updatedRx.DataDiskID != rxBoundDisk {
			fmt.Fprintf(os.Stderr, "incremental update corrupted local identity or dataDisk: %+v\n", updatedRx)
			os.Exit(1)
		}

		st.V1RootSHA256 = v1Digest
		raw, _ := json.MarshalIndent(st, "", "  ")
		_ = os.WriteFile(stateFile, raw, 0600)
		fmt.Printf("DRIVER_PUBLISH_V1_OK v0sha=%s v1sha=%s portableBytes=%d\n", v0After, v1Digest, portableBuf.Len())

	case "select-slot":
		if len(os.Args) != 4 {
			fmt.Fprintln(os.Stderr, "select-slot requires: <poolMount> <v0|v1>")
			os.Exit(2)
		}
		slot := os.Args[3]
		var st qaState
		rawState, err := os.ReadFile(stateFile)
		if err != nil || json.Unmarshal(rawState, &st) != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		storeRoot, err := os.OpenRoot(linuxDir)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		defer storeRoot.Close()
		row, err := linuxstore.SelectSlot(storeRoot, st.InstA, slot)
		if err != nil || row.DefaultSlot != slot {
			fmt.Fprintf(os.Stderr, "SelectSlot(%s) failed: %v row=%+v\n", slot, err, row)
			os.Exit(1)
		}
		if _, err := os.Stat(filepath.Join(linuxDir, st.InstA, "v1", "root.ext4")); err != nil {
			fmt.Fprintln(os.Stderr, "SelectSlot(v0) deleted v1/root.ext4:", err)
			os.Exit(1)
		}
		fmt.Printf("DRIVER_SELECT_SLOT_OK slot=%s v1Preserved=true\n", slot)

	case "delete-and-verify":
		var st qaState
		rawState, err := os.ReadFile(stateFile)
		if err != nil || json.Unmarshal(rawState, &st) != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		storeRoot, err := os.OpenRoot(linuxDir)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		defer storeRoot.Close()
		ds := dataStore(poolMount)
		if err := ds.ReleaseInstanceBindings(st.InstA); err != nil {
			fmt.Fprintln(os.Stderr, "ReleaseInstanceBindings:", err)
			os.Exit(1)
		}
		if err := linuxstore.Delete(storeRoot, st.InstA); err != nil {
			fmt.Fprintln(os.Stderr, "linuxstore.Delete:", err)
			os.Exit(1)
		}
		if _, err := os.Lstat(filepath.Join(linuxDir, st.InstA)); !errors.Is(err, os.ErrNotExist) {
			fmt.Fprintln(os.Stderr, "instA directory still exists after Delete")
			os.Exit(1)
		}
		// Sibling Linux instance B must still verify cleanly.
		rowB, err := linuxstore.Get(storeRoot, st.InstB)
		if err != nil || rowB.InstanceID != st.InstB {
			fmt.Fprintf(os.Stderr, "sibling instB damaged after deleting instA: %v\n", err)
			os.Exit(1)
		}
		// Personal data disk must remain registered, unbound, and intact on disk.
		disk, backingPath, err := ds.Get(st.DataDiskID)
		if err != nil || disk.BoundInstanceID != "" {
			fmt.Fprintf(os.Stderr, "personal data disk damaged or still bound after OS delete: disk=%+v err=%v\n", disk, err)
			os.Exit(1)
		}
		fmt.Printf("DRIVER_DELETE_VERIFY_OK sibling=%s dataDisk=%s backing=%s\n", rowB.InstanceID, disk.DiskID, backingPath)

	default:
		fmt.Fprintln(os.Stderr, "unknown command:", cmd)
		os.Exit(2)
	}
}
