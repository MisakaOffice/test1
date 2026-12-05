package factorynative

import (
	"bytes"
	"os"
	"testing"
)

func TestLocalizeOperatorSuppliedBCD(t *testing.T) {
	name := os.Getenv("FACTORY_TEST_BCD")
	if name == "" {
		t.Skip("no local reference BCD")
	}
	template, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	origin, err := bcdTemplateIdentity(template)
	if err != nil {
		t.Fatal(err)
	}
	target := origin
	target.disk[0] ^= 0x80
	target.cache[0] ^= 0x40
	target.esp[0] ^= 0x20
	localized, err := localizeBCD(template, origin, target)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(template, localized) {
		t.Fatal("reference hive unchanged after changing all target identities")
	}
	readback, err := bcdTemplateIdentity(localized)
	if err != nil || readback != target {
		t.Fatalf("target hive readback: %v", err)
	}
	unchanged, err := bcdTemplateIdentity(template)
	if err != nil || unchanged != origin {
		t.Fatalf("reference hive was modified: %v", err)
	}
}
