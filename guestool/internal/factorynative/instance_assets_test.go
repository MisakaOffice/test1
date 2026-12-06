package factorynative

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"clouddesktop/guestool/internal/imagebundle"
	"clouddesktop/guestool/internal/vhdx"
)

func TestInstanceAssetsUseIndependentWritableLeaf(t *testing.T) {
	path := os.Getenv("FACTORY_TEST_INSTANCE_BCD")
	if path == "" {
		t.Skip("set FACTORY_TEST_INSTANCE_BCD to a verified cold-boot template")
	}
	template, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	origin, err := bcdTemplateIdentity(template)
	if err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []struct {
		name  string
		slot  imagebundle.Slot
		hasV1 bool
	}{{"V0-only", imagebundle.SlotV0, false}, {"V1-selected", imagebundle.SlotV1, true}, {"V0-with-retained-V1", imagebundle.SlotV0, true}} {
		t.Run(scenario.name, func(t *testing.T) {
			dir := t.TempDir()
			base := filepath.Join(dir, imagebundle.V0Filename)
			if err := vhdx.Create(base, vhdx.CreateOptions{VirtualDiskSize: 16 * vhdx.MiB}); err != nil {
				t.Fatal(err)
			}
			member := func(name string) (imagebundle.Member, [32]byte) {
				info, err := vhdx.Inspect(name)
				if err != nil {
					t.Fatal(err)
				}
				content, err := os.ReadFile(name)
				if err != nil {
					t.Fatal(err)
				}
				return imagebundle.Member{VirtualSize: int64(info.VirtualDiskSize), VirtualDiskID: info.VirtualDiskID.String(), DataWriteGUID: info.DataWriteGUID.String()}, sha256.Sum256(content)
			}
			v0, original := member(base)
			manifest := imagebundle.Manifest{DefaultSlot: scenario.slot, V0: v0}
			parentName := imagebundle.V0Filename
			if scenario.slot == imagebundle.SlotV1 {
				parentName = imagebundle.V1Filename
			}
			if scenario.hasV1 {
				parent := filepath.Join(dir, imagebundle.V1Filename)
				if _, err := vhdx.CreateDifferencing(base, parent, vhdx.DiffOptions{}); err != nil {
					t.Fatal(err)
				}
				version, _ := member(parent)
				manifest.V1 = &version
			}
			target := InstanceBCDTarget{DiskGUID: origin.disk, ESPPartUUID: origin.esp, CachePartUUID: origin.cache, PoolID: strings.Repeat("a", 32), InstanceID: strings.Repeat("b", 32)}
			artifacts, err := writeInstanceAssets(t.Context(), dir, manifest, target, template)
			if err != nil || len(artifacts) != 2 {
				t.Fatalf("assets=%v; err=%v", artifacts, err)
			}
			for _, artifact := range artifacts {
				data, err := os.ReadFile(filepath.Join(dir, artifact.Name))
				if err != nil || fmt.Sprintf("%x", sha256.Sum256(data)) != artifact.SHA256 {
					t.Fatalf("digest differs: %v", err)
				}
			}
			leaf, err := vhdx.Inspect(filepath.Join(dir, activeName))
			if err != nil || !leaf.HasParent || leaf.Parent.Entries["relative_path"] != `.\`+parentName || len(leaf.Parent.Entries) != 2 {
				t.Fatalf("not a relative, isolated child: %+v %v", leaf, err)
			}
			bcd, err := os.ReadFile(filepath.Join(dir, "instance.bcd"))
			if err != nil || bytes.Equal(template, bcd) {
				t.Fatalf("missing independent BCD: %v", err)
			}
			if err := VerifyInstanceBCDCopy(template, bcd, target); err != nil {
				t.Fatal(err)
			}
			if _, again := member(base); again != original {
				t.Fatal("base was modified")
			}
		})
	}
}
