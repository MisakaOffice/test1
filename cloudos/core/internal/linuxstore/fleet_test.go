package linuxstore

import (
	"clouddesktop/cloudos/core/internal/linuxbundle"
	"strings"
	"testing"
)

func TestLayerImageIdentity(t *testing.T) {
	root, row := seedLinuxInstance(t, t.TempDir(), "lab")
	defer root.Close()
	state, err := InspectLayers(root, row.InstanceID)
	if err != nil || state.LineageID != row.LineageID || len(state.V0SHA256) != 64 || state.ContentSHA256 != state.V0SHA256 {
		t.Fatal(state, err)
	}
	child := append([]linuxbundle.Member(nil), row.Members...)
	for index := range child {
		child[index].Slot = "V1"
	}
	row.Members = append(row.Members, child...)
	row.DefaultSlot = "v1"
	row.Revision = 2
	next := layerSummary(row)
	if next.V0SHA256 != state.V0SHA256 || next.ContentSHA256 == state.ContentSHA256 {
		t.Fatal(next)
	}
	row.Members[4].Stored++
	row.Members[4].Codec = "none"
	if layerSummary(row).ContentSHA256 != next.ContentSHA256 {
		t.Fatal("compression affected identity")
	}
	row.Members[4].SHA256 = strings.Repeat("f", 64)
	if layerSummary(row).ContentSHA256 == next.ContentSHA256 {
		t.Fatal("member replacement hidden")
	}
}
