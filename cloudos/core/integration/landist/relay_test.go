package landist

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"clouddesktop/cloudos/core/internal/distchunk"
	"clouddesktop/cloudos/core/internal/distnet"
	"clouddesktop/cloudos/core/internal/vhdx"
)

type chunkReader interface {
	ReadChunk(context.Context, distchunk.Hash) (io.ReadCloser, error)
}

type wireReceiver struct {
	node    *distnet.Node
	staging atomic.Pointer[distchunk.Receiver]
	served  atomic.Int64
	local   fixtureImage
	dir     string
}

func TestSyntheticOneToThreeViaTLS(t *testing.T) {
	images := fixtureImages(t)
	for _, topology := range []string{"p2p", "chain"} {
		t.Run(topology, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
			defer cancel()
			target := images[4]
			payload := fixtureManifest(t, target)
			session := distnet.Session{ID: "landist-fixture-" + topology, ManifestSHA256: distchunk.Sum(payload).String()}
			var served, corrupt atomic.Int64
			seed := startWireNode(t, "seed", distnet.Handlers{Block: func(ctx context.Context, _ distnet.Peer, _ distnet.Session, digest string) ([]byte, error) {
				data, err := wireBlock(ctx, target.source, digest)
				if len(data) > 0 && corrupt.CompareAndSwap(1, 0) {
					data[0] ^= 1
				}
				served.Add(int64(len(data)))
				return data, err
			}})
			var receivers []*wireReceiver
			for index, slot := range []int{0, 2, 3} {
				receiver := &wireReceiver{local: images[slot], dir: t.TempDir()}
				receiver.node = startWireNode(t, fmt.Sprintf("receiver-%d", index+1), distnet.Handlers{Block: receiver.block})
				receiver.open(t, target)
				pairWire(t, ctx, seed, receiver.node, session)
				receivers = append(receivers, receiver)
			}
			empty, old, newer := receivers[0], receivers[1], receivers[2]
			grantWire(t, empty.node, old.node, session)
			grantWire(t, old.node, newer.node, session)
			if topology == "p2p" {
				grantWire(t, empty.node, newer.node, session)
			}
			common := sharedMissing(t, target, old.local, newer.local)
			fromSeed := fetchWire(seed.Peer(), session)
			corrupt.Store(1)
			if err := empty.receive(ctx, fromSeed(empty.node)); !errors.Is(err, distnet.ErrIntegrity) || empty.staging.Load().Progress().VerifiedBytes != 0 {
				t.Fatalf("corrupt TLS block advanced receiver state: %v, %+v", err, empty.staging.Load().Progress())
			}
			stopAfter(t, ctx, empty, common, fromSeed(empty.node))
			viaEmpty := fetchWire(empty.node.Peer(), session)(old.node)
			stopAfter(t, ctx, old, common, preferBlock(common, viaEmpty, fromSeed(old.node)))
			if empty.served.Load() != common.Length || empty.staging.Load().Progress().Verified {
				t.Fatal("first receiver did not relay a real block before verification")
			}
			upstream := old
			if topology == "p2p" {
				upstream = empty
			}
			beforeRelay := upstream.served.Load()
			viaUpstream := fetchWire(upstream.node.Peer(), session)(newer.node)
			stopAfter(t, ctx, newer, common, preferBlock(common, viaUpstream, fromSeed(newer.node)))
			if upstream.served.Load()-beforeRelay != common.Length || upstream.staging.Load().Progress().Verified {
				t.Fatal("second transfer did not pull from an in-flight relay")
			}
			if err := upstream.node.Close(); err != nil {
				t.Fatal(err)
			}
			if reader, err := viaUpstream(ctx, common.Hash); err == nil {
				_ = reader.Close()
				t.Fatal("stopped relay answered")
			}
			if err := newer.staging.Swap(nil).Close(); err != nil {
				t.Fatal(err)
			}
			newer.open(t, target)
			if newer.staging.Load().Progress().ResumedBytes < common.Length {
				t.Fatal("reopened staging did not recover the verified relay block")
			}
			for _, receiver := range receivers {
				peerFetch := fromSeed(receiver.node)
				if receiver == upstream {
					replacement := startWireNode(t, "restart", distnet.Handlers{})
					pairWire(t, ctx, seed, replacement, session)
					peerFetch = fromSeed(replacement)
				}
				if receiver == newer {
					fallback := peerFetch
					peerFetch = func(ctx context.Context, hash distchunk.Hash) (io.ReadCloser, error) {
						if hash == common.Hash {
							return nil, errors.New("attempted to re-fetch a durable block")
						}
						return fallback(ctx, hash)
					}
				}
				if err := receiver.receive(ctx, peerFetch); err != nil {
					t.Fatal(err)
				}
				if receiver.local.source != nil {
					if _, err := os.Stat(filepath.Join(receiver.dir, "base.vhdx")); !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("existing V0 was staged again: %v", err)
					}
				}
				verifyWireCandidate(t, ctx, target, receiver)
			}
			recoverWireCorruption(t, ctx, target, newer, fromSeed(newer.node))
			head, _ := target.history.Latest()
			t.Logf("synthetic %s r%d %s: seed payload=%d, empty relay=%d, r1 relay=%d; all staged bytes verified",
				topology, head.Revision, head.ID, served.Load(), empty.served.Load(), old.served.Load())
		})
	}
}

func recoverWireCorruption(t *testing.T, ctx context.Context, target fixtureImage, receiver *wireReceiver, fetch distchunk.FetchFunc) {
	t.Helper()
	staging := receiver.staging.Swap(nil)
	path, ok := staging.SectionPath(distchunk.V1)
	if err := staging.Close(); err != nil || !ok {
		t.Fatalf("no closed, verified V1 to corrupt: %v", err)
	}
	var damaged distchunk.Chunk
	for _, chunk := range target.manifest.Sections[1].Chunks {
		if !chunk.Zero {
			damaged = chunk
			break
		}
	}
	if damaged.Length == 0 {
		t.Fatal("fixture has no nonzero V1 chunk")
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	contents[damaged.Offset] ^= 1
	if err := os.WriteFile(path, contents, 0o600); err != nil {
		t.Fatal(err)
	}
	receiver.open(t, target)
	if _, ok := receiver.staging.Load().SectionPath(distchunk.V1); ok {
		t.Fatal("damaged staged V1 stayed verified on reopen")
	}
	var downloads int
	err = receiver.staging.Load().Receive(ctx, func(ctx context.Context, hash distchunk.Hash) (io.ReadCloser, error) {
		if hash != damaged.Hash {
			return nil, fmt.Errorf("attempted to refetch a healthy block %s", hash)
		}
		downloads++
		return fetch(ctx, hash)
	}, nil)
	if err != nil || downloads != 1 {
		t.Fatalf("corrupt staging recovery fetched %d blocks, expected exactly one: %v", downloads, err)
	}
	verifyWireCandidate(t, ctx, target, receiver)
}

func startWireNode(t *testing.T, name string, handlers distnet.Handlers) *distnet.Node {
	t.Helper()
	node, err := distnet.Start(distnet.Config{Name: name, BindIP: netip.MustParseAddr("127.0.0.1"), Timeout: 1500 * time.Millisecond, Handlers: handlers})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = node.Close() })
	return node
}

func wireBlock(ctx context.Context, source chunkReader, digest string) ([]byte, error) {
	hash, err := distchunk.ParseHash(digest)
	if err != nil {
		return nil, err
	}
	reader, err := source.ReadChunk(ctx, hash)
	if errors.Is(err, distchunk.ErrChunkUnavailable) {
		return nil, distnet.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	return io.ReadAll(io.LimitReader(reader, distchunk.MaxChunkSize+1))
}

func (receiver *wireReceiver) block(ctx context.Context, _ distnet.Peer, _ distnet.Session, digest string) ([]byte, error) {
	staging := receiver.staging.Load()
	if staging == nil {
		return nil, distnet.ErrNotFound
	}
	data, err := wireBlock(ctx, staging, digest)
	receiver.served.Add(int64(len(data)))
	return data, err
}

func pairWire(t *testing.T, ctx context.Context, seed, receiver *distnet.Node, session distnet.Session) {
	t.Helper()
	invitation, err := seed.Invite(ctx, receiver.Peer(), session)
	if err != nil || invitation.State != distnet.Pending {
		t.Fatalf("invite %s: %+v, %v", receiver.Peer().Name, invitation, err)
	}
	incoming := receiver.Invitations()
	if len(incoming) != 1 || incoming[0].Peer != seed.Peer() || incoming[0].Session != session || incoming[0].ID != invitation.ID {
		t.Fatalf("untrusted incoming invitation: %+v", incoming)
	}
	if err := receiver.Respond(invitation.ID, true); err != nil {
		t.Fatal(err)
	}
	if state, err := seed.PairingStatus(ctx, invitation); err != nil || state != distnet.Accepted {
		t.Fatalf("pairing: %s, %v", state, err)
	}
}

func grantWire(t *testing.T, left, right *distnet.Node, session distnet.Session) {
	t.Helper()
	if err := left.Authorize(right.Peer(), session); err != nil {
		t.Fatal(err)
	}
	if err := right.Authorize(left.Peer(), session); err != nil {
		t.Fatal(err)
	}
}

func (receiver *wireReceiver) open(t *testing.T, target fixtureImage) {
	t.Helper()
	var sealed []distchunk.SealedSection
	if receiver.local.base != "" {
		file, err := os.Open(receiver.local.base)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = file.Close() })
		base := receiver.local.manifest.Sections[0]
		sealed = append(sealed, distchunk.SealedSection{
			SectionSource: distchunk.SectionSource{Name: distchunk.V0, Size: base.Size, Reader: file}, Digest: base.Digest,
		})
	}
	staging, err := distchunk.OpenReceiver(receiver.dir, target.manifest, target.manifest.Root(), sealed...)
	if err != nil {
		t.Fatal(err)
	}
	receiver.staging.Store(staging)
	t.Cleanup(func() {
		if receiver.staging.CompareAndSwap(staging, nil) {
			_ = staging.Close()
		}
	})
}

func (receiver *wireReceiver) receive(ctx context.Context, fetch distchunk.FetchFunc) error {
	var reuse distchunk.FetchFunc
	if receiver.local.source != nil {
		reuse = receiver.local.source.ReadChunk
	}
	return receiver.staging.Load().Receive(ctx, fetch, reuse)
}

func fetchWire(peer distnet.Peer, session distnet.Session) func(*distnet.Node) distchunk.FetchFunc {
	return func(node *distnet.Node) distchunk.FetchFunc {
		return func(ctx context.Context, hash distchunk.Hash) (io.ReadCloser, error) {
			data, err := node.FetchBlock(ctx, peer, session, hash.String())
			if err != nil {
				return nil, err
			}
			return io.NopCloser(bytes.NewReader(data)), nil
		}
	}
}

func sharedMissing(t *testing.T, target, old, newer fixtureImage) distchunk.Block {
	t.Helper()
	oldBlocks := make(map[distchunk.Block]bool)
	for _, block := range deltaFor(t, target, old).Missing {
		oldBlocks[block] = true
	}
	newerBlocks := deltaFor(t, target, newer).Missing
	for _, block := range newerBlocks[:max(0, len(newerBlocks)-1)] {
		if oldBlocks[block] {
			return block
		}
	}
	t.Fatal("no shared missing block before the final r2 block")
	return distchunk.Block{}
}

func preferBlock(block distchunk.Block, preferred, fallback distchunk.FetchFunc) distchunk.FetchFunc {
	return func(ctx context.Context, hash distchunk.Hash) (io.ReadCloser, error) {
		if hash == block.Hash {
			return preferred(ctx, hash)
		}
		return fallback(ctx, hash)
	}
}

func stopAfter(t *testing.T, ctx context.Context, receiver *wireReceiver, block distchunk.Block, fetch distchunk.FetchFunc) {
	t.Helper()
	pause := errors.New("fixture paused after observing verified relay")
	reached := false
	err := receiver.receive(ctx, func(ctx context.Context, hash distchunk.Hash) (io.ReadCloser, error) {
		if reached {
			return nil, pause
		}
		reached = hash == block.Hash
		return fetch(ctx, hash)
	})
	progress := receiver.staging.Load().Progress()
	if !errors.Is(err, pause) || progress.Verified || progress.VerifiedBytes < block.Length {
		t.Fatalf("missing in-flight block checkpoint: %v, %+v", err, progress)
	}
}

func verifyWireCandidate(t *testing.T, ctx context.Context, target fixtureImage, receiver *wireReceiver) {
	t.Helper()
	staging := receiver.staging.Load()
	if _, ok := staging.SectionPath(distchunk.V1); ok {
		t.Fatal("unverified candidate exposed")
	}
	if err := staging.Verify(ctx); err != nil {
		t.Fatal(err)
	}
	paths := make(map[distchunk.SectionName]string)
	for _, section := range target.manifest.Sections {
		path, ok := staging.SectionPath(section.Name)
		if section.Name == distchunk.V0 && receiver.local.base != "" && !ok {
			path = receiver.local.base
		} else if !ok || filepath.Dir(path) != receiver.dir {
			t.Fatalf("missing or non-local candidate: %q", path)
		}
		data, err := os.ReadFile(path)
		if err != nil || int64(len(data)) != section.Size || distchunk.Sum(data) != section.Digest {
			t.Fatalf("verified %s differs from source: %v", section.Name, err)
		}
		paths[section.Name] = path
	}
	if err := vhdx.VerifyChild(paths[distchunk.V0], paths[distchunk.V1]); err != nil {
		t.Fatal(err)
	}
}
