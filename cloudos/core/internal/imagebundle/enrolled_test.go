package imagebundle

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"testing"
)

type diagnosticMember struct {
	stream io.ReadWriter
	slot   byte
}

func (member diagnosticMember) ReadAt(output []byte, offset int64) (int, error) {
	var header [13]byte
	header[0] = member.slot
	binary.BigEndian.PutUint64(header[1:], uint64(offset))
	binary.BigEndian.PutUint32(header[9:], uint32(len(output)))
	if _, err := member.stream.Write(header[:]); err != nil {
		return 0, err
	}
	return io.ReadFull(member.stream, output)
}

type diagnosticPipe struct {
	io.Reader
	io.Writer
}

func TestOperatorSuppliedOfflineImageExport(t *testing.T) {
	probe, target := os.Getenv("CLOUDOS_OFFLINE_BUNDLE_FIXTURE"), os.Getenv("CLOUDOS_OFFLINE_BUNDLE_OUTPUT")
	if probe == "" && target == "" {
		t.Skip("optional offline published baseline QA fixture")
	}
	if probe == "" || target == "" {
		t.Fatal("both diagnostic fixture and new output path are required")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	command := exec.CommandContext(ctx, "python", "-B", probe)
	input, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	command.Stderr = os.Stderr
	if err = command.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = input.Close(); cancel(); _ = command.Wait() }()
	var n [4]byte
	if _, err = io.ReadFull(output, n[:]); err != nil {
		t.Fatal(err)
	}
	size := binary.BigEndian.Uint32(n[:])
	if size == 0 || size > 2048 {
		t.Fatal("invalid diagnostic metadata")
	}
	payload := make([]byte, size)
	if _, err = io.ReadFull(output, payload); err != nil {
		t.Fatal(err)
	}
	var desc []struct {
		Size   int64
		SHA256 string
	}
	if err = json.Unmarshal(payload, &desc); err != nil || len(desc) != 2 {
		t.Fatal("fixture must contain two enrolled roles", err)
	}
	pipe := diagnosticPipe{output, input}
	options := qemuOptions(t)
	base := Source{Size: desc[0].Size, SHA256: desc[0].SHA256, Reader: diagnosticMember{pipe, 0}}
	child := Source{Size: desc[1].Size, SHA256: desc[1].SHA256, Reader: diagnosticMember{pipe, 1}}
	if os.Getenv("CLOUDOS_OFFLINE_BUNDLE_INSPECT_ONLY") == "1" {
		failedToEncode := false
		sentinel := make([]byte, 16)
		if _, err := rand.Read(sentinel); err != nil {
			t.Fatal(err)
		}
		options.QEMUImg = hex.EncodeToString(sentinel)
		options.Progress = func(stage Stage, _, _ int64) {
			if stage == StageEncode {
				failedToEncode = true
			}
		}
		_, err = Export(ctx, target, ExportRequest{SystemID: "win10-ltsc", DefaultSlot: SlotV1, V0: base, V1: &child, Options: options})
		if !failedToEncode || !errors.Is(err, exec.ErrNotFound) {
			t.Fatalf("real enrolled input rejected before encoding: %v", err)
		}
		return
	}
	manifest, err := Export(ctx, target, ExportRequest{SystemID: "win10-ltsc", DefaultSlot: SlotV1, V0: base, V1: &child, Options: options})
	if err != nil {
		t.Fatal(err)
	}
	if manifest.V1 == nil || manifest.V1.SHA256 != child.SHA256 || manifest.V0.SHA256 != base.SHA256 {
		t.Fatal("published hashes changed")
	}
}
