package layerboot

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTrialESPIsExplicitAndResemblesNeitherInstallNorHostBootSelection(t *testing.T) {
	request := BundleRequest{Loader: fixtureEFI(t), Output: filepath.Join(t.TempDir(), "unused"), Volume: testVolume, Directory: `\systems\demo`, Image: "r-initial-guest.qcow2"}
	for _, guid := range []string{testVolume, "00000000-0000-0000-0000-000000000000", "bad"} {
		request.TrialESP = guid
		if _, err := Stage(request); err == nil {
			t.Fatalf("accepted unsafe ESP: %s", guid)
		}
		if _, err := os.Lstat(request.Output); !os.IsNotExist(err) {
			t.Fatal("bad ESP created output")
		}
	}
	request.TrialESP = "78cb6762-6203-4be2-ad48-c4475e83008f"
	result, err := Stage(request)
	if err != nil || result.TrialESP != request.TrialESP || result.BootNext || result.WindowsReady {
		t.Fatalf("bundle=%+v err=%v", result, err)
	}
	fallback := filepath.Join(request.Output, "EFI", "BOOT", "BOOTX64.EFI")
	copy, err := os.ReadFile(fallback)
	if err != nil {
		t.Fatal(err)
	}
	loader, _ := os.ReadFile(request.Loader)
	if string(copy) != string(loader) {
		t.Fatal("fallback is not the actual CloudOS loader")
	}
	without := request
	without.TrialESP = ""
	without.Output = filepath.Join(t.TempDir(), "normal")
	if _, err := Stage(without); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(without.Output, "EFI", "BOOT")); !os.IsNotExist(err) {
		t.Fatal("ordinary handoff unexpectedly created a fallback loader")
	}
}
