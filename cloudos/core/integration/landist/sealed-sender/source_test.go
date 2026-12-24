package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"

	"clouddesktop/cloudos/core/internal/distchunk"
	"clouddesktop/cloudos/core/internal/imagebundle"
	"clouddesktop/cloudos/core/internal/lancontrol"
)

func TestSealedRegionReaderDoesNotExposeAdjacentBytes(t *testing.T) {
	data := bytes.Repeat([]byte{42}, 4096)
	path := filepath.Join(t.TempDir(), "raw-fixture.bin")
	if err := os.WriteFile(path, append(append(make([]byte, 512), data...), 91), 0600); err != nil {
		t.Fatal(err)
	}
	spec := region{Path: path, Offset: 512, Size: int64(len(data)), SHA256: fmt.Sprintf("%x", sha256.Sum256(data))}
	source, file, err := openRegion(spec)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	output := make([]byte, len(data)+1)
	if count, err := source.Reader.ReadAt(output, 0); count != len(data) || err != io.EOF || !bytes.Equal(output[:count], data) || output[count] != 0 {
		t.Fatalf("region read = %d, %v", count, err)
	}
	spec.Size += 512
	if _, file, err := openRegion(spec); err == nil {
		file.Close()
		t.Fatal("accepted a span beyond the file")
	}
}

func TestSealedSenderHasNoReceiverOrReferenceOperation(t *testing.T) {
	backend := sealedBackend{}
	ctx := context.Background()
	manifest := imagebundle.Manifest{}
	if _, err := backend.Install(ctx, manifest, ""); err == nil {
		t.Fatal("sender fabricated an install receipt")
	}
	if err := backend.Register(ctx, "win10-ltsc", nil); err == nil {
		t.Fatal("sender fabricated a release")
	}
}

func TestSealedSenderRequiresExactReceiverFingerprint(t *testing.T) {
	ip := netip.MustParseAddr("192.0.2.2")
	pin := distchunk.Sum([]byte("receiver identity"))
	peer := lancontrol.Peer{ID: pin.String(), Fingerprint: pin.String(), IP: ip.String()}
	state := lancontrol.Snapshot{Peers: []lancontrol.Peer{peer}}
	if got, err := confirmedReceiver(state, ip, pin); err != nil || got != peer {
		t.Fatalf("matching peer rejected: %+v, %v", got, err)
	}
	if _, err := confirmedReceiver(state, ip, distchunk.Sum([]byte("other identity"))); err == nil {
		t.Fatal("accepted a different receiver fingerprint")
	}
	if _, err := confirmedReceiver(state, netip.MustParseAddr("192.0.2.3"), pin); err == nil {
		t.Fatal("accepted the same fingerprint at a different address")
	}
}

func TestReadProgressCountsOnlyNewSequentialBytes(t *testing.T) {
	var reports []int64
	const payload = "0123456789"
	reader, err := monitorReads(bytes.NewReader([]byte(payload)), int64(len(payload)), "guest-index",
		func(phase string, completed, total int64, elapsed time.Duration) error {
			if phase != "guest-index" || total != int64(len(payload)) || elapsed < 0 {
				t.Fatalf("unexpected progress: %q %d %d %s", phase, completed, total, elapsed)
			}
			reports = append(reports, completed)
			return nil
		})
	if err != nil {
		t.Fatal(err)
	}
	output := make([]byte, 5)
	for _, offset := range []int64{5, 0, 0, 5, 5} {
		if count, err := reader.ReadAt(output, offset); count != len(output) || err != nil {
			t.Fatalf("offset %d: read %d, %v", offset, count, err)
		}
	}
	if len(reports) != 2 || reports[0] != 0 || reports[1] != int64(len(payload)) {
		t.Fatalf("unexpected progress reports %v", reports)
	}
}

func TestSealedSenderRejectsV1WithoutSourceRelease(t *testing.T) {
	if _, err := openBackend(context.Background(), descriptor{SystemID: "win10-ltsc", V1: &region{}}); err == nil {
		t.Fatal("allowed an unregistered V1 source")
	}
}
