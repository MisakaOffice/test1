package factorynative

import "testing"

func TestPublishedProtectionTargetsOnlyGeneratedImmutableFiles(t *testing.T) {
	for _, name := range []string{"version-1.vhdx", "blank-2.vhdx", "version-10.vhdx"} {
		if !mutableProtectionTarget(name) {
			t.Fatalf("rejected %s", name)
		}
	}
	for _, name := range []string{"active.vhdx", "base.vhdx", "blank.vhdx", "version-00.vhdx", "version-0.vhdx", "../version-1.vhdx", "version-1.vhdx:stream", "version-1.vhdx\n", "VERSION-1.VHDX", "version-99999999999999999999999.vhdx"} {
		if mutableProtectionTarget(name) {
			t.Fatalf("accepted %q", name)
		}
	}
}
