package linuxbundle

import (
	"bytes"
	"context"
	"crypto/sha256"
	"io"
	"strings"
	"testing"
)

func fixture(slots int) (Release, []Input, [][]byte) {
	release := Release{SystemID: "ubuntu-desktop", LineageID: strings.Repeat("a", 32), Revision: 1}
	var inputs []Input
	var contents [][]byte
	for slot := 0; slot < slots; slot++ {
		for index, kind := range []string{"kernel", "initrd", "root.ext4"} {
			data := bytes.Repeat([]byte{byte(7 + slot), byte(index)}, 1111+index*1000)
			inputs = append(inputs, Input{Slot: []string{"V0", "V1"}[slot], Kind: kind, Size: int64(len(data)), Reader: bytes.NewReader(data)})
			contents = append(contents, data)
		}
	}
	return release, inputs, contents
}

func TestRoundTrip(t *testing.T) {
	ctx := context.Background()
	for _, format := range []Format{Raw, QCOW2} {
		for _, slots := range []int{1, 2} {
			release, inputs, contents := fixture(slots)
			var out bytes.Buffer
			if slots == 2 {
				release.Revision = 2
				release.ParentSHA256 = strings.Repeat("b", 64)
			}
			info, err := Pack(ctx, &out, format, release, inputs)
			if err != nil {
				t.Fatal(err)
			}
			reader := bytes.NewReader(out.Bytes())
			preview, err := Preview(ctx, reader, reader.Size())
			if err != nil || preview.Digest != info.Digest || preview.Manifest.Release != release {
				t.Fatal(preview, err)
			}
			if digest, err := ManifestDigest(preview.Manifest); err != nil || digest != info.Digest {
				t.Fatal("receipt digest differs from package", digest, err)
			}
			if matched, err := Recognize(ctx, reader, reader.Size()); !matched || err != nil {
				t.Fatal("Linux package was not recognized", matched, err)
			}
			buffers := make([]bytes.Buffer, len(inputs))
			targets := make([]io.Writer, len(inputs))
			for i := range buffers {
				targets[i] = &buffers[i]
			}
			if err = ExtractTo(ctx, reader, reader.Size(), sha256.Sum256([]byte("other approval")), targets); err == nil || buffers[0].Len() != 0 {
				t.Fatal("wrong approval accepted or written")
			}
			if err = ExtractTo(ctx, reader, reader.Size(), info.Digest, targets); err != nil {
				t.Fatal(err)
			}
			for i := range contents {
				if !bytes.Equal(contents[i], buffers[i].Bytes()) {
					t.Fatal("wrong member", i)
				}
			}
		}
	}
}

func TestRejectInvalidInventory(t *testing.T) {
	release, inputs, _ := fixture(2)
	ctx := context.Background()
	for _, count := range []int{0, 1, 2, 4, 5} {
		if _, err := Pack(ctx, io.Discard, QCOW2, release, inputs[:count]); err == nil {
			t.Fatal(count)
		}
	}
	inputs[0].Kind = "../kernel"
	if _, err := Pack(ctx, io.Discard, Raw, release, inputs); err == nil {
		t.Fatal("path accepted")
	}
}
