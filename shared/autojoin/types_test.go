package autojoin

import (
	"encoding/hex"
	"testing"
)

func TestJoinSecretsAreIndependent(t *testing.T) {
	first := NewSecret()
	if raw, err := hex.DecodeString(first); err != nil || len(raw) != 32 || first == NewSecret() {
		t.Fatal("expected independent 256-bit secrets")
	}
}
