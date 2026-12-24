package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/netip"
	"time"

	"clouddesktop/cloudos/core/internal/distchunk"
	"clouddesktop/cloudos/core/internal/distnet"
	"clouddesktop/cloudos/core/internal/imagebundle"
	"clouddesktop/cloudos/core/internal/lancontrol"
)

func v0Preview(manifest imagebundle.Manifest) ([]byte, error) {
	if manifest.V1 != nil || manifest.Release != nil || manifest.V0.Size <= 0 || manifest.SystemID == "" {
		return nil, fmt.Errorf("preview-only supports one verified V0 without a V1 revision")
	}
	return json.Marshal(map[string]any{
		"target":    map[string]any{"system": manifest.SystemID, "base": manifest.V0.SHA256, "revision": 0},
		"baseBytes": manifest.V0.Size, "childBytes": 0, "topology": "p2p",
	})
}

func offerPreview(ctx context.Context, nic string, receiver netip.Addr, pin distchunk.Hash, manifest imagebundle.Manifest, emit func(any) error) error {
	var bind netip.Addr
	interfaces, err := lancontrol.Interfaces()
	if err != nil {
		return err
	}
	for _, candidate := range interfaces {
		if candidate.Name == nic {
			bind, err = netip.ParseAddr(candidate.IP)
			if err != nil {
				return err
			}
			break
		}
	}
	node, err := distnet.Start(distnet.Config{BindIP: bind, Interface: nic, Port: distnet.DefaultPort, Name: "CloudOS sealed QA — preview only"})
	if err != nil {
		return err
	}
	defer node.Close()
	if err := emit(map[string]any{"phase": "ready", "fingerprint": node.Peer().Pin, "previewOnly": true}); err != nil {
		return err
	}
	peer, _, err := node.Probe(ctx, receiver.String())
	if err != nil {
		return err
	}
	if peer.Pin != pin.String() {
		return fmt.Errorf("receiver fingerprint differs from the local console; nothing was offered")
	}
	if err := emit(map[string]any{"phase": "receiver-pin-verified", "ip": receiver.String(), "fingerprint": peer.Pin}); err != nil {
		return err
	}
	preview, err := v0Preview(manifest)
	if err != nil {
		return err
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	session := distnet.Session{ID: hex.EncodeToString(nonce[:]), ManifestSHA256: distchunk.Sum(append([]byte("cloudos/qa-preview-only\x00"), preview...)).String(), Preview: string(preview)}
	invitation, err := node.Invite(ctx, peer, session)
	if err != nil {
		return err
	}
	if err := emit(map[string]any{"phase": "preview-offered", "offerId": invitation.ID, "senderPin": node.Peer().Pin,
		"receiverPin": peer.Pin, "action": "do-not-accept", "v0Bytes": manifest.V0.Size, "revision": 0}); err != nil {
		return err
	}
	window := time.NewTimer(5 * time.Minute)
	defer window.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-window.C:
		return emit(map[string]any{"phase": "preview-window-closed", "payloadBytes": 0})
	}
}
