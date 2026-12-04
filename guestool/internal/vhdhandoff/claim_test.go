package vhdhandoff

import (
	"bytes"
	"testing"
	"time"
)

func TestClaimAuthenticatesExactIdentityAndExpiry(t *testing.T) {
	now := time.Unix(1800000000, 0)
	key := bytes.Repeat([]byte{47}, 32)
	claim := Claim{CachePARTUUID: "7b8ac541-882b-4fb1-8083-d4655a62b524", OwnerID: "local01", WindowsSID: "S-1-5-21-100-200-300-1001",
		DiskID: "bae4e120-1708-49f7-aa76-b2fbfe589cf7", DataPARTUUID: "f960c812-b802-4f12-8cd8-b15b28d2dc02", Nonce: "e37baa3afb5d516d8dc5b6428e571300", ExpiresUnix: now.Add(time.Minute).Unix()}
	encoded, err := Encode(claim, key, now)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Decode(encoded, key, now.Add(30*time.Second))
	if got != claim || err != nil {
		t.Fatalf("decoded %+v: %v", got, err)
	}
	for name, broken := range map[string]struct {
		data []byte
		key  []byte
		time time.Time
	}{
		"different owner": {bytes.Replace(encoded, []byte("local01"), []byte("local02"), 1), key, now},
		"trailing JSON":   {append(bytes.Clone(encoded), []byte(`{}`)...), key, now},
		"duplicate":       {append([]byte(`{"protocol":1,`), encoded[1:]...), key, now},
		"wrong key":       {encoded, bytes.Repeat([]byte{48}, 32), now},
		"expired":         {encoded, key, now.Add(time.Minute)},
		"excessive TTL":   {encoded, key, now.Add(-MaxLifetime)},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Decode(broken.data, broken.key, broken.time); err == nil {
				t.Fatal("untrusted claim accepted")
			}
		})
	}
	claim.OwnerID = "../../Administrator"
	if _, err := Encode(claim, key, now); err == nil {
		t.Fatal("path-like owner accepted")
	}
}
