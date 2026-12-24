package landist

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"clouddesktop/cloudos/core/internal/distchunk"
	"clouddesktop/cloudos/core/internal/distnet"
	"clouddesktop/cloudos/core/internal/factorynative"
	"clouddesktop/cloudos/core/internal/imagebundle"
	"clouddesktop/cloudos/core/internal/imagerelease"
	"clouddesktop/cloudos/core/internal/lancontrol"
)

const realExportID = "d788e5944c78f2a1844dd3d620c400f997bbd5c36e11de4ebb2025f81565bd27"
const realBaseDigest = "0b6f7fc59f8e22221ffcf13aec72affbefdd0904cec86eea1793e3810eb97890"

type nativeBytesEndpoint struct {
	*fixtureBackend
	request imagebundle.ExportRequest
	checks  int
}

func (end *nativeBytesEndpoint) Inspect(ctx context.Context) (factorynative.DistributionState, error) {
	state, err := end.fixtureBackend.Inspect(ctx)
	state.SystemID = end.request.SystemID
	state.V0Bytes = end.request.V0.Size
	state.V1Bytes = end.request.V1.Size
	return state, err
}

func (end *nativeBytesEndpoint) Export(_ context.Context, use func(imagebundle.Manifest, imagebundle.ExportRequest) error) error {
	return use(end.exported, end.request)
}

func (end *nativeBytesEndpoint) Preview(ctx context.Context, manifest imagebundle.Manifest) (factorynative.DistributionPreview, error) {
	preview, err := end.fixtureBackend.Preview(ctx, manifest)
	if err != nil {
		return preview, err
	}
	preview.State, err = end.Inspect(ctx)
	return preview, err
}

func (end *nativeBytesEndpoint) Stage(ctx context.Context, manifest imagebundle.Manifest, token string, use factorynative.DistributionUse) error {
	preview, err := end.Preview(ctx, manifest)
	if err != nil || !preview.CanInstall || preview.Token != token || preview.Action != "delta" {
		return fmt.Errorf("test stage refused: %+v %w", preview, err)
	}
	root, err := os.OpenRoot(end.working)
	if err != nil {
		return err
	}
	defer root.Close()
	return use(factorynative.DistributionScratch{Root: root, Path: end.working, State: preview.State, Sources: &end.request, FreeBytes: uint64(manifest.V1.Size + 64<<20)})
}

func (end *nativeBytesEndpoint) Install(ctx context.Context, manifest imagebundle.Manifest, token string) (factorynative.DistributionReceipt, error) {
	var empty factorynative.DistributionReceipt
	preview, err := end.Preview(ctx, manifest)
	if err != nil || !preview.CanInstall || preview.Token != token || preview.Action != "delta" || manifest.Release == nil {
		return empty, fmt.Errorf("test readback refused: %+v %w", preview, err)
	}
	file, err := os.Open(filepath.Join(end.working, imagebundle.V1Filename))
	if err != nil {
		return empty, err
	}
	defer file.Close()
	stat, err := file.Stat()
	if err != nil || stat.Size() != manifest.V1.Size {
		return empty, errors.New("target length differs")
	}
	hash := sha256.New()
	if _, err = io.Copy(hash, file); err != nil {
		return empty, err
	}
	if hex.EncodeToString(hash.Sum(nil)) != manifest.V1.SHA256 {
		return empty, errors.New("target readback failed")
	}
	if _, err = os.Stat(filepath.Join(end.working, imagebundle.V0Filename)); !errors.Is(err, os.ErrNotExist) {
		return empty, errors.New("V0 was staged on an incremental receive")
	}
	head, _ := manifest.Release.Latest()
	if head.ID != realExportID {
		return empty, errors.New("unexpected target release")
	}
	id, err := json.Marshal([]any{"cloudos/distribution-manifest/v1", manifest})
	if err != nil {
		return empty, err
	}
	end.checks++
	return factorynative.DistributionReceipt{SystemID: manifest.SystemID, ManifestHash: distchunk.Sum(id).String(), V0Digest: manifest.V0.SHA256, V1Digest: manifest.V1.SHA256, Revision: 3, ReleaseID: head.ID, Bootable: true}, nil
}

func TestOperatorRealRevisionBytesResumeReceipt(t *testing.T) {
	if os.Getenv("CLOUDOS_REAL_BYTES_LOOPBACK") != "1" {
		t.Skip("requires the pinned LTSC evidence and opt-in to read its VHDX files")
	}
	const basePath = `E:\CloudOS-Landist-QA\sealed-reference\base.vhdx`
	const scratch = `C:\CloudOS-Landist-QA`
	const nonce = "d80f1ee17c3b1fbd901e03a2"
	const reserve = uint64(18 << 30)
	capacity := syscall.NewLazyDLL("kernel32.dll").NewProc("GetDiskFreeSpaceExW")
	volume, _ := syscall.UTF16PtrFromString(scratch)
	checkSpace := func(extra uint64) error {
		var free uint64
		ok, _, err := capacity.Call(uintptr(unsafe.Pointer(volume)), uintptr(unsafe.Pointer(&free)), 0, 0)
		if ok == 0 {
			return err
		}
		if free < reserve+extra {
			return fmt.Errorf("insufficient bounded QA scratch: have %d need %d", free, reserve+extra)
		}
		return nil
	}
	actual, err := filepath.EvalSymlinks(scratch)
	if err != nil || actual != scratch {
		t.Fatal("refusing redirected scratch")
	}
	if err := checkSpace(1197473792 + 160<<20); err != nil {
		t.Fatal(err)
	}
	path, err := filepath.EvalSymlinks(basePath)
	if err != nil || path != basePath {
		t.Fatal("unexpected source path")
	}
	wp, _ := syscall.UTF16PtrFromString(path)
	handle, err := syscall.CreateFile(wp, syscall.GENERIC_READ, syscall.FILE_SHARE_READ, nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	base := os.NewFile(uintptr(handle), path)
	defer base.Close()
	baseInfo, err := base.Stat()
	if err != nil || baseInfo.Size() != 38658899968 {
		t.Fatal("sealed source size mismatch")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 9*time.Minute)
	defer cancel()
	command := exec.CommandContext(ctx, "python", "-B", `../../../tests/landist_reuse_readonly.py`, "--stream", "--backup", "retained-r1", "--backup", "settle-"+nonce)
	command.Stderr = os.Stderr
	pipe, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = command.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if command.ProcessState == nil {
			_ = command.Process.Kill()
			_ = command.Wait()
		}
	}()
	reader := bufio.NewReaderSize(pipe, 256<<10)
	header, err := reader.ReadSlice('\n')
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		BaseDigest string
		Release    imagerelease.History
		Published  struct {
			Bytes         int
			CatalogDigest string
		}
	}
	if err = json.Unmarshal(header, &rows); err != nil || len(rows) != 2 {
		t.Fatal("invalid offline catalog stream", err)
	}
	endpoints := make([]*nativeBytesEndpoint, 0, 2)
	for index, row := range rows {
		expectedBytes := []int{951058432, 1197473792}[index]
		expectedID := []string{"3b904c0a61907f225092bfee40e99d08fc709a25b27fa1cd1606260c5d50c624", realExportID}[index]
		head, _ := row.Release.Latest()
		if head.ID != expectedID || row.BaseDigest != realBaseDigest || row.Published.Bytes != expectedBytes || row.Release.Match("win10-ltsc", realBaseDigest, row.Published.CatalogDigest) != nil {
			t.Fatal("unapproved sealed revision")
		}
		child := make([]byte, expectedBytes)
		if _, err = io.ReadFull(reader, child); err != nil {
			t.Fatal(err)
		}
		if distchunk.Sum(child).String() != row.Published.CatalogDigest {
			t.Fatal("V1 input failed SHA-256")
		}
		request := imagebundle.ExportRequest{SystemID: "win10-ltsc", DefaultSlot: imagebundle.SlotV1, V0: imagebundle.Source{Reader: base, Size: baseInfo.Size(), SHA256: realBaseDigest}, V1: &imagebundle.Source{Reader: bytes.NewReader(child), Size: int64(len(child)), SHA256: row.Published.CatalogDigest}, Release: &row.Release}
		manifest, err := imagebundle.DescribeSealed(ctx, request)
		if err != nil {
			t.Fatal(err)
		}
		endpoints = append(endpoints, &nativeBytesEndpoint{fixtureBackend: &fixtureBackend{local: fixtureImage{base: path}, exported: manifest, free: 2 << 30}, request: request})
	}
	if _, err = reader.ReadByte(); err != io.EOF {
		t.Fatal("trailing source data")
	}
	if err = command.Wait(); err != nil {
		t.Fatal(err)
	}
	work, err := os.MkdirTemp(scratch, "real-bytes-")
	if err != nil {
		t.Fatal(err)
	}
	endpoints[0].working = work
	defer func() {
		for _, name := range []string{imagebundle.V1Filename, "chunks.state"} {
			if err := os.Remove(filepath.Join(work, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Error(err)
			}
		}
		if err := os.Remove(work); err != nil {
			t.Error(err)
		}
	}()
	nic := fixtureLoopbackNIC(t)
	checkLoopbackAliases(t, nic)
	port := reserveFixturePort(t)
	var resumed atomic.Bool
	var acks atomic.Int32
	var lock sync.Mutex
	seen := make(map[string]bool)
	var before, after, duplicate int64
	checkpoint := make(chan struct{})
	var once sync.Once
	seed := faultCoordinator(t, nic, port, 11, endpoints[1], func(h distnet.Handlers) distnet.Handlers {
		block, receipt := h.Block, h.Receipt
		h.Block = func(ctx context.Context, p distnet.Peer, s distnet.Session, hash string) ([]byte, error) {
			second := resumed.Load()
			lock.Lock()
			enough := before >= 16<<20
			lock.Unlock()
			if enough && !second {
				once.Do(func() { close(checkpoint) })
				<-ctx.Done()
				return nil, ctx.Err()
			}
			data, err := block(ctx, p, s, hash)
			if err == nil {
				lock.Lock()
				if second {
					after += int64(len(data))
					if seen[hash] {
						duplicate += int64(len(data))
					}
				} else {
					seen[hash] = true
					before += int64(len(data))
				}
				lock.Unlock()
			}
			return data, err
		}
		h.Receipt = func(ctx context.Context, p distnet.Peer, s distnet.Session, raw []byte) error {
			if err := receipt(ctx, p, s, raw); err != nil {
				return err
			}
			if acks.Add(1) == 1 {
				panic(http.ErrAbortHandler)
			}
			return nil
		}
		return h
	})
	defer seed.Close()
	receiver := coordinator(t, nic, port, 12, endpoints[0])
	defer receiver.Close()
	enterFaultPair(t, ctx, seed, receiver, nic)
	first := sendFaultOffer(t, ctx, seed, receiver)
	if first.Action != "delta" || first.Behind != 2 {
		t.Fatal(first)
	}
	t.Log("signed r1 → r3 delta invitation accepted")
	waitCoordinator(t, ctx, receiver, func(lancontrol.Snapshot) bool {
		select {
		case <-checkpoint:
			return true
		default:
			return false
		}
	})
	wireCommand(t, ctx, receiver, lancontrol.Request{Verb: "cancel"})
	waitCoordinator(t, ctx, receiver, func(s lancontrol.Snapshot) bool { return s.Phase == "cancelled" })
	waitCoordinator(t, ctx, seed, func(s lancontrol.Snapshot) bool { return s.Phase == "failed" })
	t.Log("receiver paused with a persisted candidate; reopening service")
	receiver.Close()
	if err := checkSpace(32 << 20); err != nil {
		t.Fatal(err)
	}
	resumed.Store(true)
	receiver = coordinator(t, nic, port, 12, endpoints[0])
	defer receiver.Close()
	wireCommand(t, ctx, receiver, lancontrol.Request{Verb: "enter", Role: "receiver", Interface: nic})
	second := sendFaultOffer(t, ctx, seed, receiver)
	if second.ID == first.ID {
		t.Fatal("reused invitation")
	}
	done := func(s lancontrol.Snapshot) bool { return s.Phase == "done" }
	rx := waitCoordinator(t, ctx, receiver, done)
	tx := waitCoordinator(t, ctx, seed, done)
	lock.Lock()
	defer lock.Unlock()
	confirmed := false
	for _, peer := range tx.Peers {
		confirmed = confirmed || peer.Fingerprint == rx.Fingerprint && peer.Revision == 3 && completedPeer(peer)
	}
	if before <= 0 || after <= 0 || duplicate != 0 || acks.Load() != 2 || endpoints[0].checks != 1 || rx.Revision != 3 || !confirmed {
		t.Fatalf("invalid result first=%d after=%d dup=%d acks=%d", before, after, duplicate, acks.Load())
	}
	t.Logf("REAL_V1_BYTES_LOOPBACK (test readback backend; not native install): first=%d resumed=%d duplicated=%d checks=%d receipts=%d release=%s", before, after, duplicate, endpoints[0].checks, acks.Load(), realExportID)
}
