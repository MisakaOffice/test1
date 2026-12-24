package lanservice

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"clouddesktop/cloudos/core/internal/distchunk"
	"clouddesktop/cloudos/core/internal/distnet"
	"clouddesktop/cloudos/core/internal/imagebundle"
	"clouddesktop/cloudos/core/internal/lancontrol"
)

type progressExportBackend struct {
	Backend
	started chan struct{}
	ready   chan struct{}
	request imagebundle.ExportRequest
}

func (backend progressExportBackend) Export(ctx context.Context, use func(imagebundle.Manifest, imagebundle.ExportRequest) error) error {
	close(backend.started)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-backend.ready:
	}
	base := imagebundle.Member{Slot: imagebundle.SlotV0, Size: backend.request.V0.Size, SHA256: backend.request.V0.SHA256}
	return use(imagebundle.Manifest{SystemID: "win", V0: base}, backend.request)
}

type gatedIndexRead struct {
	*bytes.Reader
	ctx     context.Context
	blocked chan struct{}
	resume  chan struct{}
}

func (reader gatedIndexRead) ReadAt(data []byte, offset int64) (int, error) {
	if offset == 128<<10 {
		close(reader.blocked)
		select {
		case <-reader.resume:
		case <-reader.ctx.Done():
			return 0, reader.ctx.Err()
		}
	}
	return reader.Reader.ReadAt(data, offset)
}

func TestSenderReportsLocalIndexProgressThroughSnapshot(t *testing.T) {
	for _, cancel := range []bool{false, true} {
		name := "pair"
		if cancel {
			name = "cancel"
		}
		t.Run(name, func(t *testing.T) {
			ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
			defer stop()
			receiver := relayNode(t, "receiver", nil)
			sender := relayNode(t, "sender", nil)
			data := make([]byte, 2<<20)
			digest := sha256.Sum256(data)
			reader := gatedIndexRead{bytes.NewReader(data), ctx, make(chan struct{}), make(chan struct{})}
			backend := progressExportBackend{started: make(chan struct{}), ready: make(chan struct{}), request: imagebundle.ExportRequest{
				V0: imagebundle.Source{Reader: reader, Size: int64(len(data)), SHA256: hex.EncodeToString(digest[:])},
			}}
			target := receiver.Peer()
			mode := &mode{node: sender, ctx: ctx, backend: backend, prefix: netip.MustParsePrefix("127.0.0.0/8"),
				view: lancontrol.Snapshot{Role: "sender"}, peers: map[string]*member{
					target.Pin: {endpoint: target, state: brief{System: "win", Empty: true}, view: lancontrol.Peer{Action: "full"}},
				}}
			defer func() { stop(); mode.wg.Wait() }()
			service := &Service{current: mode}
			if err := mode.send(lancontrol.Request{Peers: []string{target.Pin}, Topology: "p2p"}); err != nil {
				t.Fatal(err)
			}
			awaitIndexProgress(t, ctx, backend.started)
			if snapshot := mode.snapshot(); snapshot.Phase != "preparing" || !strings.Contains(snapshot.Message, "封存映像") {
				t.Errorf("no export-preflight feedback: phase=%q message=%q", snapshot.Phase, snapshot.Message)
			}
			close(backend.ready)
			awaitIndexProgress(t, ctx, reader.blocked)
			snapshot := mode.snapshot()
			if snapshot.Phase != "indexing" || snapshot.Message != "创建本地索引：已读取 0.125 MiB / 2 MiB" {
				t.Errorf("no actual read progress before completion: phase=%q message=%q", snapshot.Phase, snapshot.Message)
			}
			if snapshot.Completed != 0 || snapshot.Total != 0 || snapshot.Rate != 0 || snapshot.Forwarded != 0 || snapshot.Retries != 0 || len(receiver.Invitations()) != 0 {
				t.Fatal("indexing reported network transfer or opened pairing")
			}
			if cancel {
				if _, err := service.Command(ctx, lancontrol.Request{Verb: "cancel"}); err != nil {
					t.Fatal(err)
				}
				close(reader.resume)
				awaitIndexProgress(t, ctx, mode.task.done)
				if snapshot = mode.snapshot(); snapshot.Phase != "cancelled" || strings.Contains(snapshot.Message, "已读取") || len(receiver.Invitations()) != 0 {
					t.Fatalf("cancelled index advertised sending: %+v", snapshot)
				}
				return
			}
			close(reader.resume)
			for mode.snapshot().Phase != "pairing" {
				if err := wait(ctx, 5*time.Millisecond); err != nil {
					t.Fatalf("did not advance to pairing: %+v", mode.snapshot())
				}
			}
			if snapshot = mode.snapshot(); snapshot.Message != "" || snapshot.Completed != 0 || snapshot.Rate != 0 {
				t.Fatalf("pairing carried over index progress: %+v", snapshot)
			}
		})
	}
}

func awaitIndexProgress(t *testing.T, ctx context.Context, event <-chan struct{}) {
	t.Helper()
	select {
	case <-event:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

type shortIndexRead struct{}

func (shortIndexRead) ReadAt(data []byte, _ int64) (int, error) {
	return copy(data, "partial"), io.EOF
}

func TestLocalIndexProgressAccountsForReadBytesAndVerifiedCache(t *testing.T) {
	ctx := context.Background()
	cache := t.TempDir()
	base := bytes.Repeat([]byte("base"), 1<<18)
	child := bytes.Repeat([]byte("child"), 1<<16)
	request := imagebundle.ExportRequest{
		V0: imagebundle.Source{Reader: bytes.NewReader(base), Size: int64(len(base)), SHA256: distchunk.Sum(base).String()},
		V1: &imagebundle.Source{Reader: bytes.NewReader(child), Size: int64(len(child)), SHA256: distchunk.Sum(child).String()},
	}
	var observed []indexProgress
	notify := func(status indexProgress) { observed = append(observed, status) }
	total := request.V0.Size + request.V1.Size
	if _, _, err := indexedProgress(ctx, cache, request, nil, notify); err != nil {
		t.Fatal(err)
	}
	if len(observed) < 3 || observed[0] != (indexProgress{total: total}) || observed[len(observed)-1] != (indexProgress{read: total, total: total}) {
		t.Fatalf("cold index reports: %+v", observed)
	}
	request.V0.Reader = noImageReads{}
	if err := os.WriteFile(filepath.Join(cache, request.V1.SHA256+".index"), []byte("invalid index"), 0600); err != nil {
		t.Fatal(err)
	}
	observed = nil
	if _, _, err := indexedProgress(ctx, cache, request, nil, notify); err != nil {
		t.Fatal(err)
	}
	if observed[1] != (indexProgress{reused: request.V0.Size, total: total}) || observed[len(observed)-1] != (indexProgress{read: request.V1.Size, reused: request.V0.Size, total: total}) {
		t.Fatalf("mixed cache/cold index reports: %+v", observed)
	}
	request.V1.Reader = noImageReads{}
	observed = nil
	if _, _, err := indexedProgress(ctx, cache, request, nil, notify); err != nil {
		t.Fatal(err)
	}
	if observed[len(observed)-1] != (indexProgress{reused: total, total: total}) {
		t.Fatalf("cache hit reported image reads: %+v", observed)
	}
	job := &job{ctx: ctx}
	sender := &mode{task: job, view: lancontrol.Snapshot{Phase: "indexing"}}
	sender.senderIndexProgress(job)(indexProgress{reused: 2 << 20, total: 2 << 20})
	if sender.view.Message != "创建本地索引：已读取 0 MiB / 2 MiB；已复用 2 MiB 的已验证索引" {
		t.Fatalf("cache reuse displayed as local reads: %q", sender.view.Message)
	}
	request.V0.Reader = shortIndexRead{}
	request.V1 = nil
	observed = nil
	if _, _, err := indexedProgress(ctx, "", request, nil, notify); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("short read: %v", err)
	}
	if observed[len(observed)-1] != (indexProgress{read: 7, total: request.V0.Size}) {
		t.Fatalf("partial reader counted requested bytes: %+v", observed)
	}
	request.V0.Reader = noImageReads{}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	observed = nil
	if _, _, err := indexedProgress(cancelled, cache, request, nil, notify); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled cache hit: %v", err)
	}
	if len(observed) > 1 {
		t.Fatalf("cancelled cache was credited: %+v", observed)
	}
}

func TestReceiverIndexingReportDoesNotStartSenderTransfer(t *testing.T) {
	ctx := context.Background()
	job := &job{ctx: ctx, selected: map[string]bool{"peer": true}}
	peer := &member{view: lancontrol.Peer{Phase: "waiting"}}
	sender := &mode{task: job, view: lancontrol.Snapshot{Phase: "pairing", Role: "sender"}, peers: map[string]*member{"peer": peer}}
	progress := sender.handlers().Progress
	if err := progress(ctx, distnet.Peer{Pin: "peer"}, job.session, pack(report{Phase: "indexing"})); err != nil {
		t.Fatal(err)
	}
	if sender.view.Phase != "pairing" || peer.view.Phase != "indexing" || sender.view.Completed != 0 || sender.view.Rate != 0 {
		t.Fatalf("receiver indexing masqueraded as sending: sender=%+v peer=%+v", sender.view, peer.view)
	}
}
