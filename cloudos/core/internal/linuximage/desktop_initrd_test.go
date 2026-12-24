package linuximage

import (
	"bytes"
	"compress/gzip"
	"io"
	"testing"
)

func TestDesktopInitrdPreservesOriginalAndAppendsCloudOSHook(t *testing.T) {
	var output bytes.Buffer
	original := []byte("opaque distro initrd")
	helper := []byte("native helper fixture")
	if err := WriteDesktopInitrd(&output, bytes.NewReader(original), helper, []byte("exit helper")); err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(output.Bytes(), original) {
		t.Fatal("lost original initramfs")
	}
	reader, err := gzip.NewReader(bytes.NewReader(output.Bytes()[(len(original)+3)&^3:]))
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	for _, required := range [][]byte{[]byte("070701"), []byte("cloudos-root\x00"), helper, []byte("cloudos-linux-shutdown\x00"), []byte("exit helper"), []byte("/cloudos-linux-shutdown prepare"), []byte("scripts/cloudos\x00"), []byte("mountroot()"), []byte("TRAILER!!!\x00")} {
		if !bytes.Contains(body, required) {
			t.Fatalf("missing %q", required)
		}
	}
}

func TestDesktopInitrdRejectsMissingInput(t *testing.T) {
	for _, input := range [][2]string{{"", "helper"}, {"initrd", ""}} {
		if err := WriteDesktopInitrd(io.Discard, bytes.NewBufferString(input[0]), []byte(input[1]), []byte("exit helper")); err == nil {
			t.Fatal("accepted empty input")
		}
	}
	if err := WriteDesktopInitrd(io.Discard, bytes.NewBufferString("original"), []byte("helper"), nil); err == nil {
		t.Fatal("accepted missing exit helper")
	}
}

func TestWinCacheInitrdReimportKeepsPublishedDigest(t *testing.T) {
	for _, extras := range [][]ExtraInitrdFile{nil, {{Name: "cloudos-ntfs3.ko", Data: []byte("module")}}} {
		helpers := []byte("helper")
		var first, second, changed bytes.Buffer
		if err := WriteDesktopInitrdWithExtras(&first, bytes.NewReader([]byte("distro-initrd")), helpers, helpers, extras); err != nil {
			t.Fatal(err)
		}
		if err := WriteDesktopInitrdWithExtras(&second, bytes.NewReader(first.Bytes()), helpers, helpers, extras); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(first.Bytes(), second.Bytes()) {
			t.Fatal("unchanged helper appended twice")
		}
		suffix, err := desktopSuffix(helpers, helpers, extras)
		if err != nil {
			t.Fatal(err)
		}
		if match, err := matchesDesktopSuffix(bytes.NewReader(first.Bytes()), int64(first.Len()), suffix); err != nil || !match {
			t.Fatal(match, err)
		}
		if err := WriteDesktopInitrdWithExtras(&changed, bytes.NewReader(first.Bytes()), []byte("new"), helpers, extras); err != nil {
			t.Fatal(err)
		}
		var fresh bytes.Buffer
		if err := WriteDesktopInitrdWithExtras(&fresh, bytes.NewReader([]byte("distro-initrd")), []byte("new"), helpers, extras); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(changed.Bytes(), fresh.Bytes()) {
			t.Fatal("reimport retained an obsolete CloudOS hook")
		}
		if match, err := matchesDesktopSuffix(bytes.NewReader(changed.Bytes()), int64(changed.Len()), suffix); err != nil || match {
			t.Fatal(match, err)
		}
	}
}

func TestDesktopInitrdWithNTFS3ExtraPayload(t *testing.T) {
	var output bytes.Buffer
	err := WriteDesktopInitrdWithExtras(
		&output,
		bytes.NewBufferString("base-initrd"),
		[]byte("root-helper"),
		[]byte("shutdown-helper"),
		[]ExtraInitrdFile{{Name: "cloudos-ntfs3.ko.zst", Mode: 0100644, Data: []byte("ZSTD-NTFS3-MODULE")}},
	)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := gzip.NewReader(bytes.NewReader(output.Bytes()[(len("base-initrd")+3)&^3:]))
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range [][]byte{
		[]byte("cloudos-ntfs3.ko.zst\x00"),
		[]byte("ZSTD-NTFS3-MODULE"),
		[]byte("insmod \"$modfile\""),
	} {
		if !bytes.Contains(body, want) {
			t.Fatalf("missing %q in upgraded initrd", want)
		}
	}
}
