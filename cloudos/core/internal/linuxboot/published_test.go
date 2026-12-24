package linuxboot_test

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"clouddesktop/cloudos/core/internal/linuxboot"
)

func TestPreflightChecksBootFilesAndCleanRootsWithoutAuthorizingBoot(t *testing.T) {
	manifest, pool := inventory("v0", "v1")
	opened := make(map[string]*os.File)
	receipts := make(map[string]linuxboot.FileReceipt)
	directory := t.TempDir()
	for index, name := range manifest.Files {
		file, err := os.CreateTemp(directory, "asset-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { file.Close() })
		data := []byte(fmt.Sprintf("boot file %d", index))
		if strings.HasSuffix(name, "/root.ext4") {
			data = make([]byte, 4096)
			binary.LittleEndian.PutUint16(data[1024+56:], 0xef53)
			binary.LittleEndian.PutUint16(data[1024+58:], 1)
			binary.LittleEndian.PutUint32(data[1024+96:], 0x42)
		}
		if _, err := file.Write(data); err != nil {
			t.Fatal(err)
		}
		opened[name] = file
		receipts[name] = linuxboot.FileReceipt{Size: int64(len(data)), SHA256: fmt.Sprintf("%x", sha256.Sum256(data))}
	}
	check := func() error { return linuxboot.PreflightPublishedFiles(t.Context(), manifest, pool, receipts, opened) }
	if err := check(); err != nil {
		t.Fatal(err)
	}
	for _, name := range manifest.Files {
		original := receipts[name]
		receipts[name] = linuxboot.FileReceipt{Size: original.Size + 1, SHA256: original.SHA256}
		if check() == nil {
			t.Fatalf("accepted wrong size: %s", name)
		}
		receipts[name] = linuxboot.FileReceipt{Size: original.Size, SHA256: "bad"}
		if check() == nil {
			t.Fatalf("accepted malformed digest: %s", name)
		}
		receipts[name] = original
		offset := int64(0)
		if strings.HasSuffix(name, "/root.ext4") {
			offset = 1024 + 58
		}
		var saved [1]byte
		if _, err := opened[name].ReadAt(saved[:], offset); err != nil {
			t.Fatal(err)
		}
		if _, err := opened[name].WriteAt([]byte{0}, offset); err != nil || check() == nil {
			t.Fatalf("corrupted %s: %v", name, err)
		}
		if _, err := opened[name].WriteAt(saved[:], offset); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := opened[base+"v1/root.ext4"].WriteAt([]byte{1}, 4095); err != nil {
		t.Fatal(err)
	}
	if err := check(); err != nil {
		t.Fatal(err)
	}
	if linuxboot.VerifyPublishedFiles(t.Context(), manifest, pool, receipts, opened) == nil {
		t.Fatal("full verification missed root data corruption after preflight")
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if !errors.Is(linuxboot.PreflightPublishedFiles(cancelled, manifest, pool, receipts, opened), context.Canceled) {
		t.Fatal("ignored cancellation")
	}
}

func TestPreflightLargeRootReadBudget(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires sparse Linux files")
	}
	manifest, pool := inventory("v0", "v1")
	opened := make(map[string]*os.File)
	receipts := make(map[string]linuxboot.FileReceipt)
	directory := t.TempDir()
	for _, name := range manifest.Files {
		file, err := os.CreateTemp(directory, "sparse-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { file.Close() })
		data := make([]byte, 2048)
		binary.LittleEndian.PutUint16(data[1024+56:], 0xef53)
		binary.LittleEndian.PutUint16(data[1024+58:], 1)
		binary.LittleEndian.PutUint32(data[1024+96:], 0x42)
		if _, err := file.Write(data); err != nil {
			t.Fatal(err)
		}
		size := int64(len(data))
		if strings.HasSuffix(name, "/root.ext4") {
			size = 4 << 30
			if err := file.Truncate(size); err != nil {
				t.Fatal(err)
			}
		}
		opened[name] = file
		receipts[name] = linuxboot.FileReceipt{Size: size, SHA256: fmt.Sprintf("%x", sha256.Sum256(data))}
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := linuxboot.PreflightPublishedFiles(ctx, manifest, pool, receipts, opened); err != nil {
		t.Fatal(err)
	}
}

type recordingMemo struct {
	known      map[string]bool
	remembered []string
}

func (memo *recordingMemo) Known(name string, _ linuxboot.FileReceipt, _ os.FileInfo) bool {
	return memo.known[name]
}

func (memo *recordingMemo) Remember(name string, _ linuxboot.FileReceipt, _, _ os.FileInfo) {
	memo.remembered = append(memo.remembered, name)
}

func TestVerifyMemoSkipsKnownFilesButStillChecksIdentity(t *testing.T) {
	manifest, pool := inventory("v0")
	opened := make(map[string]*os.File)
	receipts := make(map[string]linuxboot.FileReceipt)
	dir := t.TempDir()
	for index, path := range manifest.Files {
		content := []byte(fmt.Sprintf("memo artifact %d", index))
		name := filepath.Join(dir, fmt.Sprint(index))
		if err := os.WriteFile(name, content, 0600); err != nil {
			t.Fatal(err)
		}
		file, err := os.Open(name)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { file.Close() })
		opened[path] = file
		receipts[path] = linuxboot.FileReceipt{Size: int64(len(content)), SHA256: fmt.Sprintf("%x", sha256.Sum256(content))}
	}
	memo := &recordingMemo{known: map[string]bool{}}
	if err := linuxboot.VerifyPublishedFilesMemo(t.Context(), manifest, pool, receipts, opened, memo); err != nil {
		t.Fatal(err)
	}
	if len(memo.remembered) != len(manifest.Files) {
		t.Fatalf("remembered %v", memo.remembered)
	}
	tampered := manifest.Files[0]
	saved := receipts[tampered]
	receipts[tampered] = linuxboot.FileReceipt{Size: saved.Size, SHA256: strings.Repeat("0", 64)}
	memo = &recordingMemo{known: map[string]bool{tampered: true}}
	if err := linuxboot.VerifyPublishedFilesMemo(t.Context(), manifest, pool, receipts, opened, memo); err != nil {
		t.Fatalf("known file was re-hashed: %v", err)
	}
	if linuxboot.VerifyPublishedFilesMemo(t.Context(), manifest, pool, receipts, opened, &recordingMemo{}) == nil {
		t.Fatal("unknown tampered file accepted")
	}
	receipts[tampered] = linuxboot.FileReceipt{Size: saved.Size + 1, SHA256: saved.SHA256}
	if linuxboot.VerifyPublishedFilesMemo(t.Context(), manifest, pool, receipts, opened, memo) == nil {
		t.Fatal("memo bypassed size check")
	}
}

func TestPublishedFilesRequireAllSlotDigestsAndNoAliases(t *testing.T) {
	manifest, pool := inventory("v0", "v1")
	opened := make(map[string]*os.File)
	receipts := make(map[string]linuxboot.FileReceipt)
	dir := t.TempDir()
	for index, path := range manifest.Files {
		content := []byte(fmt.Sprintf("verified artifact %d", index))
		name := filepath.Join(dir, fmt.Sprint(index))
		if err := os.WriteFile(name, content, 0600); err != nil {
			t.Fatal(err)
		}
		file, err := os.Open(name)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { file.Close() })
		opened[path] = file
		receipts[path] = linuxboot.FileReceipt{Size: int64(len(content)), SHA256: fmt.Sprintf("%x", sha256.Sum256(content))}
	}
	check := func() error { return linuxboot.VerifyPublishedFiles(t.Context(), manifest, pool, receipts, opened) }
	if err := check(); err != nil {
		t.Fatal(err)
	}
	path := manifest.Files[0]
	saved := receipts[path]
	delete(receipts, path)
	if check() == nil {
		t.Fatal("accepted missing receipt")
	}
	receipts[path] = saved
	receipts[path] = linuxboot.FileReceipt{Size: saved.Size, SHA256: strings.Repeat("0", 64)}
	if check() == nil {
		t.Fatal("accepted tampered data")
	}
	receipts[path] = saved
	other := manifest.Files[len(manifest.Files)-1]
	opened[other] = opened[path]
	receipts[other] = saved
	if check() == nil {
		t.Fatal("accepted one file as two independently registered artifacts")
	}
}
