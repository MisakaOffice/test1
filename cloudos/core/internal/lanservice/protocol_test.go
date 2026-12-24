package lanservice

import (
	"clouddesktop/cloudos/core/internal/imagerelease"
	"strings"
	"testing"
)

func TestDecisionRejectsUnrelatedOlderHead(t *testing.T) {
	digest := func(s string) string { return strings.Repeat(s, 64) }
	h, err := imagerelease.New("win", digest("a"), strings.Repeat("b", 32), digest("c"))
	if err != nil {
		t.Fatal(err)
	}
	h, err = h.Append(digest("d"))
	if err != nil {
		t.Fatal(err)
	}
	local := brief{System: "win", Base: digest("a"), Child: digest("c"), Revision: 1, Head: digest("e"), Line: h.Records[0].LineageID}
	remote := local
	remote.Head = h.Records[1].ID
	remote.Revision = 2
	remote.Child = digest("d")
	if action, _, _ := decision(local, previewInfo{Target: remote}, &h); action != "conflict" {
		t.Fatalf("fork: %s", action)
	}
	local.Head = h.Records[0].ID
	if action, n, _ := decision(local, previewInfo{Target: remote}, &h); action != "delta" || n != 1 {
		t.Fatalf("ancestor: %s %d", action, n)
	}
}
