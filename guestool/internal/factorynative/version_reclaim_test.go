package factorynative

import (
	"testing"

	"clouddesktop/guestool/internal/vhdx"
)

func TestReclaimDetectsObservedChildrenByPathOrLinkage(t *testing.T) {
	const imageName = "version-7.vhdx"
	guid, err := vhdx.NewGUID()
	if err != nil {
		t.Fatal(err)
	}
	parent := &vhdx.Info{DataWriteGUID: guid}
	for _, test := range []struct {
		name, key, path, linkage string
		want                     bool
	}{
		{"relative", vhdx.ParentKeyRelativePath, `.\VERSION-7.VHDX`, "", true},
		{"absolute", vhdx.ParentKeyAbsoluteWin32Path, `W:\CloudOS\Boot\version-7.vhdx`, "", true},
		{"linkage despite renamed locator", vhdx.ParentKeyRelativePath, `.\different-name.vhdx`, guid.Braced(), true},
		{"unrelated", vhdx.ParentKeyRelativePath, `.\version-70.vhdx`, "", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			child := &vhdx.Info{HasParent: true, Parent: &vhdx.ParentLocator{Entries: map[string]string{
				test.key: test.path, vhdx.ParentKeyLinkage: test.linkage,
			}}}
			if got := versionRefersTo(child, imageName, parent); got != test.want {
				t.Fatalf("reference=%t, want %t", got, test.want)
			}
		})
	}
}
