package linuxroot

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const example = "boot=cloudos root=cloudos cloudos.host=10203040-5060-789a-bcde-f01234567890 cloudos.instance=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa cloudos.slot=v0 cloudos.mode=restore"

func TestCacheImagesUseSelectedInstance(t *testing.T) {
	choice, err := shutdownSelection(strings.ReplaceAll(example, "v0", "v1"))
	if err != nil {
		t.Fatal(err)
	}
	base := "CloudOS/Systems/Linux-" + choice.instance
	if choice.directory() != "cloudos-linux/"+choice.instance+"/v1" || choice.cacheImage() != base+"/v1/root.ext4" || choice.cacheLayer(false) != base+"/persistent/v1.ext4" || choice.cacheLayer(true) != base+"/draft.ext4" {
		t.Fatalf("incorrect storage paths for %+v", choice)
	}
}

func TestStorageReceiptDoesNotFollowLinks(t *testing.T) {
	choice, err := parseSelection(example)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	name := filepath.Join(dir, "instance.json")
	const disk = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	const cache = "10325476-0004-1234-8888-123456789abc"
	body := `{"instanceId":"` + choice.instance + `","poolPartuuid":"` + choice.host + `","cachePartuuid":"` + cache + `","dataDiskId":"` + disk + `"}`
	if err := os.WriteFile(name, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	if dataID, cacheID, err := choice.storageReceipt(dir); err != nil || dataID != disk || cacheID != cache {
		t.Fatal(dataID, cacheID, err)
	}
	if err := os.Rename(name, name+".other"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(name+".other", name); err != nil {
		t.Skip(err)
	}
	if _, _, err := choice.storageReceipt(dir); err == nil {
		t.Fatal("accepted redirected storage binding")
	}
}

func TestSelection(t *testing.T) {
	for _, input := range []string{example, strings.ReplaceAll(example, "restore", "persist"), strings.ReplaceAll(example, "v0", "v1")} {
		choice, err := parseSelection(input)
		if err != nil || !strings.HasPrefix(choice.directory(), "cloudos-linux/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa/v") {
			t.Fatal(choice, err)
		}
	}
	for _, input := range []string{"", example + " cloudos.mode=restore", example + " cloudos.path=/root", strings.ReplaceAll(example, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "../beta"), strings.ReplaceAll(example, "v0", "v2"), strings.ReplaceAll(example, "restore", "keep"), strings.ReplaceAll(example, "10203040-5060-789a-bcde-f01234567890", "00000000-0000-0000-0000-000000000000"), strings.ReplaceAll(example, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", strings.Repeat("0", 32))} {
		if _, err := parseSelection(input); err == nil {
			t.Fatalf("accepted %q", input)
		}
	}
}
