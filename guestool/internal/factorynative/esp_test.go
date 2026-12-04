package factorynative

import (
	"os"
	"testing"
)

func TestOperatorSuppliedMicrosoftEFI(t *testing.T) {
	path := os.Getenv("FACTORY_TEST_EFI")
	if path == "" {
		t.Skip("set FACTORY_TEST_EFI to an exported Microsoft EFI loader")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkMicrosoftEFI(data); err != nil {
		t.Fatalf("checkMicrosoftEFI: %v", err)
	}
	t.Logf("checkMicrosoftEFI accepted %d bytes as an x64 EFI application", len(data))
}
