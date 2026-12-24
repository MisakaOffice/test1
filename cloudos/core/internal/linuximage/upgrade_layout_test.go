package linuximage

import (
	"bytes"
	"compress/gzip"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestReadWinCacheHelpersChecksBuildAndRole(t *testing.T) {
	dir := t.TempDir()
	build := exec.CommandContext(t.Context(), "go", "build", "-trimpath", "-o", dir, "../../cmd/cloudos-linux-root", "../../cmd/cloudos-linux-shutdown")
	build.Env = append(os.Environ(), "GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=0")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build test helpers: %v: %s", err, output)
	}
	root, shutdown := filepath.Join(dir, "cloudos-linux-root"), filepath.Join(dir, "cloudos-linux-shutdown")
	helper, exit, err := ReadWinCacheHelpers(root, shutdown)
	if err != nil {
		t.Fatal(err)
	}
	var old, fresh, refreshed bytes.Buffer
	base := bytes.Repeat([]byte("Ubuntu"), 22001)
	if err := WriteDesktopInitrd(&old, bytes.NewReader(base), helper, []byte("previous shutdown")); err != nil {
		t.Fatal(err)
	}
	if err := WriteDesktopInitrd(&fresh, bytes.NewReader(base), helper, exit); err != nil {
		t.Fatal(err)
	}
	if err := RefreshWinCacheInitrd(&refreshed, bytes.NewReader(old.Bytes()), int64(old.Len()), helper, exit); err != nil || !bytes.Equal(refreshed.Bytes(), fresh.Bytes()) {
		t.Fatalf("real helper refresh differs from clean build: %v", err)
	}
	if _, _, err := ReadWinCacheHelpers(shutdown, root); err == nil {
		t.Fatal("accepted swapped helpers")
	}
	if err := os.WriteFile(root, []byte("not a Linux executable"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReadWinCacheHelpers(root, shutdown); err == nil {
		t.Fatal("accepted invalid helper")
	}
}

func TestRefreshWinCacheInitrdReplacesStackedHooks(t *testing.T) {
	for _, module := range []string{"", "cloudos-ntfs3.ko", "cloudos-ntfs3.ko.zst", "cloudos-ntfs3.ko.xz", "cloudos-ntfs3.ko.gz"} {
		t.Run("module="+module, func(t *testing.T) {
			var distro bytes.Buffer
			distro.WriteString("microcode\x00\x00\x00")
			compressed := gzip.NewWriter(&distro)
			if _, err := compressed.Write([]byte("unrelated compressed distro member")); err != nil {
				t.Fatal(err)
			}
			if err := compressed.Close(); err != nil {
				t.Fatal(err)
			}
			var extras []ExtraInitrdFile
			if module != "" {
				extras = []ExtraInitrdFile{{Name: module, Data: []byte("slot-specific module")}}
			}
			var stacked, fresh, refreshed bytes.Buffer
			stacked.Write(distro.Bytes())
			for _, files := range [][]ExtraInitrdFile{nil, extras} {
				suffix, err := desktopSuffix([]byte("old root"), []byte("old shutdown"), files)
				if err != nil {
					t.Fatal(err)
				}
				stacked.Write(make([]byte, (-stacked.Len())&3))
				stacked.Write(suffix)
			}
			root, shutdown := []byte("new root"), []byte("new shutdown")
			if err := WriteDesktopInitrdWithExtras(&fresh, bytes.NewReader(distro.Bytes()), root, shutdown, extras); err != nil {
				t.Fatal(err)
			}
			if err := RefreshWinCacheInitrd(&refreshed, bytes.NewReader(stacked.Bytes()), int64(stacked.Len()), root, shutdown); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(refreshed.Bytes(), fresh.Bytes()) {
				t.Fatal("old hook retained or distribution/module bytes changed")
			}
			var again bytes.Buffer
			if err := RefreshWinCacheInitrd(&again, bytes.NewReader(refreshed.Bytes()), int64(refreshed.Len()), root, shutdown); err != nil || !bytes.Equal(again.Bytes(), refreshed.Bytes()) {
				t.Fatalf("refresh is not idempotent: %v", err)
			}
		})
	}
}

func TestWinCacheReimportReplacesLegacyRootOnlyHook(t *testing.T) {
	var legacy, want, got bytes.Buffer
	legacy.WriteString("base")
	compressed := gzip.NewWriter(&legacy)
	archive := newArchive(compressed)
	for _, entry := range []ExtraInitrdFile{
		{Name: "cloudos-root", Mode: 0100755, Data: []byte("legacy helper")},
		{Name: "scripts/cloudos", Mode: 0100644, Data: []byte("mountroot() { /cloudos-root; }")},
	} {
		if err := archive.add(entry.Name, entry.Mode, entry.Data); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.close(); err != nil {
		t.Fatal(err)
	}
	if err := compressed.Close(); err != nil {
		t.Fatal(err)
	}
	root, shutdown := []byte("root"), []byte("shutdown")
	suffix, err := desktopSuffix(root, shutdown, nil)
	if err != nil {
		t.Fatal(err)
	}
	legacy.Write(make([]byte, (-legacy.Len())&3))
	legacy.Write(suffix)
	if match, err := matchesDesktopSuffix(bytes.NewReader(legacy.Bytes()), int64(legacy.Len()), suffix); err != nil || match {
		t.Fatalf("stacked hook passed sealed slot check: %v, %v", match, err)
	}
	if err := WriteDesktopInitrd(&want, bytes.NewReader([]byte("base")), root, shutdown); err != nil {
		t.Fatal(err)
	}
	if err := WriteDesktopInitrd(&got, bytes.NewReader(legacy.Bytes()), root, shutdown); err != nil || !bytes.Equal(got.Bytes(), want.Bytes()) {
		t.Fatalf("failed to normalize legacy initrd: %v", err)
	}
}

func TestRefreshWinCacheInitrdRefusesUnrecognizedAndDamagedTail(t *testing.T) {
	suffix, err := desktopSuffix([]byte("root"), []byte("shutdown"), nil)
	if err != nil {
		t.Fatal(err)
	}
	unknown, err := desktopSuffix([]byte("root"), []byte("shutdown"), []ExtraInitrdFile{{Name: "other", Data: []byte("unknown")}})
	if err != nil {
		t.Fatal(err)
	}
	badCRC := bytes.Clone(suffix)
	badCRC[len(badCRC)-8] ^= 1
	for _, tail := range [][]byte{nil, suffix[:len(suffix)-1], badCRC, append(bytes.Clone(suffix), 'x'), unknown} {
		source := append([]byte("base"), tail...)
		var out bytes.Buffer
		if err := RefreshWinCacheInitrd(&out, bytes.NewReader(source), int64(len(source)), []byte("root"), []byte("exit")); err == nil || out.Len() != 0 {
			t.Fatal("published an ambiguous or invalid initrd")
		}
	}
}
