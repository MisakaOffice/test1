package usbmedia

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func commandResult(t *testing.T, destination any, args ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	output, err := exec.CommandContext(ctx, "/usr/local/libexec/cloudos-runtime", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v: %s", args[0], err, output)
	}
	var reply struct {
		OK     bool            `json:"ok"`
		Result json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(output, &reply); err != nil || !reply.OK {
		t.Fatalf("%s: %s", args[0], output)
	}
	if err := json.Unmarshal(reply.Result, destination); err != nil {
		t.Fatal(err)
	}
}

func TestDisposableLiveUSBImport(t *testing.T) {
	if runtime.GOOS != "linux" || os.Getenv("CLOUDOS_USB_FIXTURE_SMOKE") != "1" {
		t.Skip("requires a disposable CloudOS Live guest with the two named USB fixtures")
	}
	const library = "/tci/systems"
	filesystem, err := exec.Command("findmnt", "-n", "-o", "FSTYPE", "-T", library).Output()
	if err != nil || !slices.Contains([]string{"overlay", "tmpfs"}, strings.TrimSpace(string(filesystem))) {
		t.Fatal("refusing to test on a persistent system library")
	}
	entries, err := os.ReadDir(library)
	if err != nil || len(entries) != 0 {
		t.Fatal("fixture test requires an empty disposable library")
	}
	var volumes struct {
		Devices []struct{ ID, Label string } `json:"devices"`
	}
	commandResult(t, &volumes, "list-import-media")
	if len(volumes.Devices) != 2 {
		t.Fatalf("expected the two USB fixtures, got %+v", volumes.Devices)
	}
	ids := map[string]string{}
	for _, device := range volumes.Devices {
		ids[device.Label] = device.ID
	}
	for _, fixture := range []struct{ label, dir, file, checksumVar string }{
		{"USBSTICK", "Images", "School USB.qcow2", "CLOUDOS_QA_STICK_SHA256"},
		{"USBHDD", "Archive", "Portable HDD.QCOW2", "CLOUDOS_QA_HDD_SHA256"},
	} {
		t.Run(fixture.label, func(t *testing.T) {
			id := ids[fixture.label]
			expected := os.Getenv(fixture.checksumVar)
			if id == "" || len(expected) != sha256.Size*2 {
				t.Fatal("fixture device or expected source hash missing")
			}
			type entry struct{ Path, Kind string }
			var listing struct {
				Entries []entry `json:"entries"`
			}
			commandResult(t, &listing, "browse-import-media", "--device-id", id)
			if !slices.Contains(listing.Entries, entry{fixture.dir, "directory"}) {
				t.Fatalf("root: %+v", listing.Entries)
			}
			commandResult(t, &listing, "browse-import-media", "--device-id", id, "--directory", fixture.dir)
			relative := fixture.dir + "/" + fixture.file
			if !slices.Contains(listing.Entries, entry{relative, "image"}) {
				t.Fatalf("directory: %+v", listing.Entries)
			}
			var record struct {
				ID, SHA256 string
				ImagePath  string `json:"image_path"`
			}
			commandResult(t, &record, "import-media-image", "--device-id", id, "--relative-path", relative)
			if record.SHA256 != expected || !filepath.IsLocal(record.ID) || record.ImagePath != filepath.Join(library, record.ID, "image.qcow2") {
				t.Fatalf("unexpected published record: %+v", record)
			}
			image, err := os.Open(record.ImagePath)
			if err != nil {
				t.Fatal(err)
			}
			defer image.Close()
			digest := sha256.New()
			if _, err := io.Copy(digest, image); err != nil {
				t.Fatal(err)
			}
			if hex.EncodeToString(digest.Sum(nil)) != expected {
				t.Fatal("published content does not match the original fixture")
			}
			t.Logf("%s: imported %s, SHA-256 %s", fixture.label, relative, expected)
		})
	}
	var discovery struct {
		Systems []struct{ ID string } `json:"systems"`
		Disks   []json.RawMessage     `json:"disks"`
	}
	commandResult(t, &discovery, "discover")
	if len(discovery.Systems) != 2 || len(discovery.Disks) != 0 {
		t.Fatalf("expected two local systems and zero deployment disks: %+v", discovery)
	}
}
