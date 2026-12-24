package runtime

import "testing"

func TestRegisteredImportKeepsRootReserve(t *testing.T) {
	for _, example := range []struct {
		free, size, reserve uint64
		ok                  bool
	}{{30, 18, 12, true}, {29, 18, 12, false}, {1, 2, 12, false}, {0, 1, 0, false}, {15, 0, 12, false}, {^uint64(0), ^uint64(0), 1, false}} {
		if got := enoughForImport(example.free, example.size, example.reserve); got != example.ok {
			t.Errorf("%+v: %v", example, got)
		}
	}
}
