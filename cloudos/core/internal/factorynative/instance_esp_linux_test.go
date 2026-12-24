package factorynative

import (
	"bytes"
	"strings"
	"testing"

	"clouddesktop/cloudos/core/internal/systemcatalog"
)

func TestInstanceESPRejectsMismatchedIdentityBeforeMount(t *testing.T) {
	registered := fixtureProfile(t)
	data := gptFixture(t, registered)
	table, err := readGPT(bytes.NewReader(data), uint64(len(data)), 512)
	if err != nil {
		t.Fatal(err)
	}
	state := identity{disk: diskTarget{table: table}}
	for _, field := range []string{"disk", "esp", "cache"} {
		t.Run(field, func(t *testing.T) {
			target := InstanceBCDTarget{registered.disk, registered.esp, registered.cache, strings.Repeat("a", 32), strings.Repeat("b", 32)}
			switch field {
			case "disk":
				target.DiskGUID[0] ^= 1
			case "esp":
				target.ESPPartUUID[0] ^= 1
			case "cache":
				target.CachePartUUID[0] ^= 1
			}
			err := deployInstanceESP(t.Context(), state, target, systemcatalog.Instance{}, nil)
			if err == nil || !strings.Contains(err.Error(), "GPT GUID differs") {
				t.Fatalf("mismatched identity: %v", err)
			}
		})
	}
}
