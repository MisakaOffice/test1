package lanservice

import (
	"bytes"
	"context"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"

	"clouddesktop/cloudos/core/internal/distchunk"
	"clouddesktop/cloudos/core/internal/factorynative"
	"clouddesktop/cloudos/core/internal/imagebundle"
	"clouddesktop/cloudos/core/internal/lancontrol"
)

type firstInstallFixture struct {
	*resumeProgressBackend
	state factorynative.DistributionState
}

func (fixture firstInstallFixture) Inspect(context.Context) (factorynative.DistributionState, error) {
	return fixture.state, nil
}

func (fixture firstInstallFixture) Preview(context.Context, imagebundle.Manifest) (factorynative.DistributionPreview, error) {
	return factorynative.DistributionPreview{State: fixture.state, CanInstall: true, Action: "full", Token: "first"}, nil
}

func (fixture firstInstallFixture) Stage(_ context.Context, _ imagebundle.Manifest, _ string, use factorynative.DistributionUse) error {
	return use(factorynative.DistributionScratch{Path: fixture.scratch, FreeBytes: 64 << 20})
}

func TestWindowsFirstInstallRejectsExistingDesktop(t *testing.T) {
	for _, state := range []factorynative.DistributionState{
		{SystemID: "win10", V0Digest: "existing"}, {SystemID: "win10", Empty: true, Pending: true},
	} {
		receiver := mode{view: lancontrol.Snapshot{Role: "receiver", WindowsFirstInstall: true}, backend: firstInstallFixture{state: state}}
		if err := receiver.inspectLocal(t.Context()); err == nil || receiver.local.System != "" {
			t.Fatalf("advertised unsafe first-install target: %+v", state)
		}
	}
}

func TestWindowsFirstInstallLoopbackReceipt(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	data := bytes.Repeat([]byte{0x5a}, distchunk.MinChunkSize)
	source := imagebundle.Source{Reader: bytes.NewReader(data), Size: int64(len(data)), SHA256: distchunk.Sum(data).String()}
	image := imagebundle.Manifest{SystemID: "win10", V0: imagebundle.Member{Slot: imagebundle.SlotV0, Size: source.Size, SHA256: source.SHA256}}
	fixture := &resumeProgressBackend{image: image, sources: imagebundle.ExportRequest{V0: source}, scratch: t.TempDir(), installing: make(chan struct{}), finish: make(chan struct{})}
	close(fixture.finish)
	sender := startModeNode(t, ctx, "windows-source", "sender", firstInstallFixture{fixture, factorynative.DistributionState{SystemID: image.SystemID, V0Bytes: source.Size, V0Digest: source.SHA256}}, nil)
	service := &Service{config: Config{
		Name:       "windows-target",
		Backend:    firstInstallFixture{fixture, factorynative.DistributionState{SystemID: image.SystemID, Empty: true, FreeBytes: 64 << 20}},
		Interfaces: func() ([]lancontrol.Interface, error) { return []lancontrol.Interface{{IP: "127.0.0.1"}}, nil },
		Prefix:     func(string, netip.Addr) (netip.Prefix, error) { return netip.MustParsePrefix("127.0.0.0/8"), nil },
	}}
	defer service.Close()
	view, err := service.Command(ctx, lancontrol.Request{Verb: "enter", Role: "receiver", WindowsFirstInstall: true})
	if err != nil || !view.WindowsFirstInstall || view.LinuxInstance != "" {
		t.Fatal(view, err)
	}
	receiver := service.current
	waitModePhase(t, ctx, receiver, "ready")
	peer := registerPeerOnSender(t, sender, receiver)
	if err := sender.send(lancontrol.Request{Peers: []string{peer}, Topology: "p2p"}); err != nil {
		t.Fatal(err)
	}
	for len(view.Offers) == 0 {
		if err := wait(ctx, 10*time.Millisecond); err != nil {
			t.Fatal(err)
		}
		view = receiver.snapshot()
	}
	offer := view.Offers[0]
	if offer.Action != "full" || offer.Fingerprint != sender.node.Peer().Pin || fixture.installed.Load() {
		t.Fatal(offer)
	}
	if _, err := service.Command(ctx, lancontrol.Request{Verb: "accept", OfferID: offer.ID}); err != nil {
		t.Fatal(err)
	}
	waitModePhase(t, ctx, receiver, "done")
	receipt := waitModePhase(t, ctx, sender, "done")
	received, err := os.ReadFile(filepath.Join(fixture.scratch, imagebundle.V0Filename))
	if err != nil || !bytes.Equal(received, data) || !fixture.installed.Load() || receipt.Peers[0].Phase != "done" {
		t.Fatal(receipt, err)
	}
}
