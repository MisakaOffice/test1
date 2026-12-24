package fleet

import (
	"strings"
	"testing"
)

func TestCompareImage(t *testing.T) {
	root, content := strings.Repeat("a", 64), strings.Repeat("b", 64)
	source := System{ID: "first", OS: "windows", Alias: "lab", Revision: "V1 r10", LineageID: "stable", V0SHA256: root, ContentSHA256: content}
	for _, test := range []struct {
		revision, hash, state string
		behind                uint64
	}{
		{"V1 r10", content, "current", 0}, {"V1 r10", root, "conflict", 0}, {"V1 r1", root, "incremental", 9}, {"V1 r11", root, "newer", 0}, {"V0", root, "incremental", 10}, {"V0 r13", root, "conflict", 0}, {"V1 r10", "", "unknown", 0}, {"V1 r0", root, "unknown", 0}, {"V1 r1x", root, "unknown", 0}, {"V1 r1", strings.Repeat("0", 64), "unknown", 0},
	} {
		target := source
		target.ID = "second"
		target.Revision = test.revision
		target.ContentSHA256 = test.hash
		got := CompareImage(source, Terminal{Systems: []System{target}})
		if got.State != test.state || got.Behind != test.behind || got.Target != target || got.Reason == "" {
			t.Errorf("%s: %+v", test.revision, got)
		}
	}
	if got := CompareImage(source, Terminal{}); got.State != "unknown" {
		t.Fatal(got)
	}
	if got := CompareImage(source, Terminal{Systems: []System{}}); got.State != "full" {
		t.Fatal(got)
	}
	for _, change := range []func(*System){func(item *System) { item.OS = "linux" }, func(item *System) { item.LineageID = "other" }, func(item *System) { item.V0SHA256 = content }, func(item *System) { item.BlockedReason = "draft" }} {
		target := source
		change(&target)
		if got := CompareImage(source, Terminal{Systems: []System{target}}); got.State != "conflict" {
			t.Error(got)
		}
	}
	other := source
	other.Alias = "LAB"
	if got := CompareImage(source, Terminal{Systems: []System{source, other}}); got.State != "conflict" {
		t.Fatal(got)
	}
}
