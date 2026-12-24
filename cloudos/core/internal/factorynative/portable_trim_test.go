package factorynative

import "testing"

func TestDiscardProofOnlyAllowsFreeAddressableNTFSClusters(t *testing.T) {
	proof := ntfsDiscardProof{start: 4096, size: 8 * 4096, cluster: 4096, bitmap: []byte{0x14}}
	for _, p := range []struct {
		pos, n uint64
		ok     bool
	}{{4096, 8192, true}, {4096 + 8191, 2, false}, {4096 + 2*4096, 512, false}, {4096 + 5*4096, 3 * 4096, true}, {4095, 512, false}, {4096 + 8*4096, 512, false}} {
		if ok := proof.free(p.pos, p.n); ok != p.ok {
			t.Errorf("at %d/%d: %v", p.pos, p.n, ok)
		}
	}
}
