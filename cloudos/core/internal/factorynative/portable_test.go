package factorynative

import (
	"clouddesktop/cloudos/core/internal/baseline"
	"clouddesktop/cloudos/core/internal/imagebundle"
	"testing"
)

func TestPortablePreviewBindsCatalogAndSelectedVolume(t *testing.T) {
	m := imagebundle.Manifest{SystemID: "win10-ltsc", DefaultSlot: imagebundle.SlotV0, V0: imagebundle.Member{Size: 8192}}
	cat := baseline.Catalog{Revision: 7, Binding: baseline.Binding{Installation: "machine-a"}}
	first := bindPortablePreview(cat, m, "media-a:file")
	cat.Revision++
	if first == bindPortablePreview(cat, m, "media-a:file") {
		t.Fatal("token survived catalog change")
	}
	cat.Revision--
	if first == bindPortablePreview(cat, m, "media-b:file") {
		t.Fatal("token survived media swap")
	}
	m.DefaultSlot = imagebundle.SlotV1
	if first == bindPortablePreview(cat, m, "media-a:file") {
		t.Fatal("token survived manifest change")
	}
}
