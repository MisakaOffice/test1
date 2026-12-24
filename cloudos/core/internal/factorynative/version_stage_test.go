package factorynative

import (
	"bytes"
	"os"
	"testing"
)

func TestVersionStageIsExactVerifiedPrivateCopy(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	name := "stage-00112233445566778899aabbccddeeff.vhdx"
	data := []byte("published blank bytes")
	digest := sumBytes(data)
	if err := stageVersionTemplate(t.Context(), root, name, bytes.NewReader(data), int64(len(data)), digest); err != nil {
		t.Fatal(err)
	}
	result, err := root.ReadFile(name)
	if err != nil || !bytes.Equal(result, data) {
		t.Fatal("template changed")
	}
	if err := stageVersionTemplate(t.Context(), root, name, bytes.NewReader(data), int64(len(data)), digest); err == nil {
		t.Fatal("overwrote stage")
	}
	other := "stage-10112233445566778899aabbccddeeff.vhdx"
	digest[0] ^= 1
	if err := stageVersionTemplate(t.Context(), root, other, bytes.NewReader(data), int64(len(data)), digest); err == nil {
		t.Fatal("accepted nonsealed bytes")
	}
	if err := stageVersionTemplate(t.Context(), root, "active.vhdx", bytes.NewReader(data), int64(len(data)), digest); err == nil {
		t.Fatal("targeted active")
	}
}
