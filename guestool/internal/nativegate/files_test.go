package nativegate

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestReadbackAndInvalidation(t *testing.T) {
	esp, cache := t.TempDir(), t.TempDir()
	const idESP = "12341234-1234-1234-1234-123412341231"
	const idCache = "12341234-1234-1234-1234-123412341234"
	const loader = "12341234-1234-1234-1234-123412341235"
	base := filepath.Join(esp, "EFI", "Microsoft", "Boot")
	control := filepath.Join(cache, "Control")
	for _, dir := range []string{base, control} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"BCD", "bootmgfw.efi"} {
		if err := os.WriteFile(filepath.Join(base, name), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	receipt := map[string]any{"protocol": 1, "ready": true, "esp_partuuid": idESP, "cache_partuuid": idCache, "loader_id": "{" + loader + "}", "active_path": `\CloudOS\Boot\active.vhdx`, "boot_selection": "default", "bcd_sha256": fmt.Sprintf("%x", sha256.Sum256([]byte("BCD"))), "bootmgfw_sha256": fmt.Sprintf("%x", sha256.Sum256([]byte("bootmgfw.efi")))}
	persist := func() {
		data, _ := json.Marshal(receipt)
		if err := os.WriteFile(filepath.Join(control, "boot-receipt.json"), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	persist()
	if err := VerifyReceipt(esp, cache, idESP, idCache); err != nil {
		t.Fatal(err)
	}
	for key, bad := range map[string]any{"ready": false, "cache_partuuid": idESP, "boot_selection": "other", "bcd_sha256": fmt.Sprintf("%064x", 1), "loader_id": "{default}", "active_path": `\CloudOS\Bases\initial\base.vhdx`} {
		old := receipt[key]
		receipt[key] = bad
		persist()
		if err := VerifyReceipt(esp, cache, idESP, idCache); err == nil {
			t.Errorf("accepted %s", key)
		}
		receipt[key] = old
	}
	pending := filepath.Join(control, "pending.json")
	if err := os.WriteFile(pending, []byte("previous handoff"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := ReplacePending(cache, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(pending); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}
