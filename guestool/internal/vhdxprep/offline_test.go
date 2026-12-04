package vhdxprep

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
)

func TestExportArgumentsBindBaseKeyAndAcceptMediaIDs(t *testing.T) {
	config := exampleConfig()
	config.Operation = Export
	config.SystemID = "media-" + strings.Repeat("a", 64)
	config.SourceVersion, config.ExportName = "2026.12", "test-update"
	config.ExportRole = "admin"
	config.ExportReserveBytes = 16 << 30
	config.BaseVersion = fmt.Sprintf("%x", sha256.Sum256([]byte(config.SystemID+"\x00"+config.SourceVersion)))
	if _, err := validateConfig(config); err != nil {
		t.Fatal(err)
	}
	conflicting := config
	conflicting.BaseVersion = testBaseKey
	if _, err := validateConfig(conflicting); err == nil {
		t.Fatal("accepted different selected base key")
	}
	conflicting = config
	conflicting.ExportName = "../outside"
	if _, err := validateConfig(conflicting); err == nil {
		t.Fatal("accepted export traversal")
	}
}

func TestWriteVerifiedViewCopiesExactLogicalBytes(t *testing.T) {
	data := []byte{0, 1, 2, 3, 0, 0, 5, 0}
	var output bytes.Buffer
	sum, err := streamHash(context.Background(), bytes.NewReader(data), &output, 7)
	if err != nil || !bytes.Equal(output.Bytes(), data[:7]) || sum != fmt.Sprintf("%x", sha256.Sum256(data[:7])) {
		t.Fatalf("unexpected export bytes %v, SHA %s, error %v", output.Bytes(), sum, err)
	}
	output.Reset()
	if sum, err := streamHash(context.Background(), bytes.NewReader(data), &output, 9); err == nil || sum != "" {
		t.Fatal("issued hash for truncated device")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if sum, err := streamHash(ctx, bytes.NewReader(data), io.Discard, 8); !errors.Is(err, context.Canceled) || sum != "" {
		t.Fatalf("issued hash for canceled copy: %q %v", sum, err)
	}
}

func TestOfflineEvidenceDoesNotSurviveFailedReadback(t *testing.T) {
	config := exampleConfig()
	config.Apply, config.ConfirmDisk = true, testDisk
	file := []byte("checked active.vhdx")
	target := &mockOfflineEvidence{data: file, identityError: errors.New("attachment lost")}
	if _, err := approveOffline(context.Background(), config, target); err == nil || target.published != nil {
		t.Fatal("approved an unverified attachment")
	}
	target.identityError = nil
	receipt, err := approveOffline(context.Background(), config, target)
	if err != nil || receipt == nil || receipt.ActiveSHA256 != fmt.Sprintf("%x", sha256.Sum256(file)) {
		t.Fatalf("unexpected offline approval: %+v, %v", receipt, err)
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(target.published, &fields) != nil || len(fields) != 4 {
		t.Fatalf("offline receipt does not match strict Linux consumer: %s", target.published)
	}
}

type mockOfflineEvidence struct {
	data, published []byte
	identityError   error
}

func (target *mockOfflineEvidence) beginApply() error { return nil }
func (target *mockOfflineEvidence) recheck() error    { return target.identityError }
func (target *mockOfflineEvidence) activeHash(ctx context.Context) (string, error) {
	return streamHash(ctx, bytes.NewReader(target.data), io.Discard, uint64(len(target.data)))
}
func (target *mockOfflineEvidence) writeOfflineReceipt(receipt OfflineReceipt) error {
	var err error
	target.published, err = json.Marshal(receipt)
	return err
}
