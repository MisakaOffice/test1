package factorynative

import (
	"testing"

	"clouddesktop/cloudos/core/internal/vhdx"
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
		{"absolute", vhdx.ParentKeyAbsoluteWin32Path, `W:\CloudOS\Systems\Windows-factory\version-7.vhdx`, "", true},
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

func TestDisposableNormalLineageAllowsPendingLogWithEnrolledParent(t *testing.T) {
	vdisk, _ := vhdx.NewGUID()
	pWrite, _ := vhdx.NewGUID()
	logID, _ := vhdx.NewGUID()
	otherWrite, _ := vhdx.NewGUID()
	parent := &vhdx.Info{
		VirtualDiskSize:    36 << 30,
		VirtualDiskID:      vdisk,
		DataWriteGUID:      pWrite,
		LogicalSectorSize:  512,
		PhysicalSectorSize: 4096,
	}
	validChild := &vhdx.Info{
		HasParent:          true,
		LogGUID:            logID,
		VirtualDiskSize:    36 << 30,
		VirtualDiskID:      vdisk,
		LogicalSectorSize:  512,
		PhysicalSectorSize: 4096,
		Parent: &vhdx.ParentLocator{
			LocatorType: vhdx.ParentLocatorTypeVHDX,
			Entries: map[string]string{
				vhdx.ParentKeyLinkage:      pWrite.Braced(),
				vhdx.ParentKeyRelativePath: `.\version-3.vhdx`,
			},
		},
	}
	if !validChild.HasPendingLog() {
		t.Fatal("expected pending log on crashed normal active.vhdx")
	}
	if err := checkVersionLineage("version-3.vhdx", parent, validChild); err == nil {
		t.Fatal("strict checkVersionLineage must still reject pending log")
	}
	if err := checkDisposableNormalLineage("version-3.vhdx", parent, validChild); err != nil {
		t.Fatalf("disposable normal lineage rejected valid parent-linked child: %v", err)
	}
	entries := validChild.Parent.Entries
	entries[vhdx.ParentKeyAbsoluteWin32Path] = `W:\CloudOS\Systems\Windows-factory\version-3.vhdx`
	entries[vhdx.ParentKeyVolumePath] = `\\?\Volume{2817075b-9813-4e35-b195-ff1dacfee662}\CloudOS\Systems\Windows-factory\version-3.vhdx`
	if err := checkDisposableNormalLineage("version-3.vhdx", parent, validChild); err != nil {
		t.Fatal(err)
	}
	delete(entries, vhdx.ParentKeyRelativePath)
	if err := checkDisposableNormalLineage("version-3.vhdx", parent, validChild); err == nil {
		t.Fatal("fallbacks replaced the required relative locator")
	}
	badParent := *validChild
	badParent.Parent = &vhdx.ParentLocator{
		LocatorType: vhdx.ParentLocatorTypeVHDX,
		Entries: map[string]string{
			vhdx.ParentKeyLinkage:      otherWrite.Braced(),
			vhdx.ParentKeyRelativePath: `.\version-3.vhdx`,
		},
	}
	if err := checkDisposableNormalLineage("version-3.vhdx", parent, &badParent); err == nil {
		t.Fatal("accepted mismatched parent linkage")
	}
}
