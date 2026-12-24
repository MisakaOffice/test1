package linuxroot

import (
	"os"
	"path/filepath"
	"testing"
)

func TestUSBTransportRequiresAnActualUSBSubsystemAncestor(t *testing.T) {
	const disk = "/sys/devices/pci0000:00/0000:00:03.0/usb1/1-2/1-2:1.0/host0/target0:0:0/0:0:0:0/block/sdb"
	for _, test := range []struct {
		ancestor, bus string
		want          bool
	}{
		{"/sys/devices/pci0000:00/0000:00:03.0/usb1/1-2", "/sys/bus/usb", true},
		{"/sys/devices/pci0000:00/0000:00:03.0", "/sys/bus/pci", false},
		{"/sys/devices/pci0000:00/0000:00:03.0/usb1", "/sys/bus/usbmisc", false},
		{"/sys", "/sys/bus/usb", false},
	} {
		actual := usbTransport(disk, func(dir string) string {
			if dir == test.ancestor {
				return test.bus
			}
			return ""
		})
		if actual != test.want {
			t.Fatalf("%s %s: got %v", test.ancestor, test.bus, actual)
		}
	}
}

func TestShutdownSelectionRequiresCloudOSRoot(t *testing.T) {
	valid := "boot=cloudos root=cloudos cloudos.host=10325476-0001-1234-8888-123456789abc cloudos.instance=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa cloudos.slot=v0 cloudos.mode=persist"
	if _, err := shutdownSelection(valid); err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{valid + " root=/dev/vda", valid + " boot=live", valid[13:], "root=/dev/vda"} {
		if _, err := shutdownSelection(line); err == nil {
			t.Fatalf("accepted %q", line)
		}
	}
}

func TestShutdownOverlayRequiresExactLayers(t *testing.T) {
	choice := selection{instance: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", slot: "v0", mode: "persist"}
	options := "rw,lowerdir=/run/cloudos-root/lower,upperdir=/run/cloudos-root/repo/cloudos-linux/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa/persistent/v0/upper,workdir=/run/cloudos-root/repo/cloudos-linux/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa/persistent/v0/work"
	if !shutdownOverlay(choice, options) {
		t.Fatal("rejected fixture")
	}
	choice.mode = "restore"
	if shutdownOverlay(choice, options) {
		t.Fatal("accepted wrong mode")
	}
	if shutdownOverlay(choice, "rw,lowerdir=/etc,upperdir=/run/cloudos-root/ram/upper,workdir=/run/cloudos-root/ram/work") {
		t.Fatal("accepted unrelated lower")
	}
	choice.mode = "persist"
	draftOpts := "rw,lowerdir=/run/cloudos-root/lower,upperdir=/run/cloudos-root/repo/cloudos-linux/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa/draft/upper,workdir=/run/cloudos-root/repo/cloudos-linux/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa/draft/work"
	if !shutdownOverlay(choice, draftOpts) {
		t.Fatal("rejected valid draft overlay")
	}
	mixedOpts := "rw,lowerdir=/run/cloudos-root/lower,upperdir=/run/cloudos-root/repo/cloudos-linux/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa/draft/upper,workdir=/run/cloudos-root/repo/cloudos-linux/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa/persistent/v0/work"
	if shutdownOverlay(choice, mixedOpts) {
		t.Fatal("accepted mismatched draft/persist upper and work")
	}
}

func TestParseInstanceDataDiskBinding(t *testing.T) {
	const inst = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const host = "10325476-0001-1234-8888-123456789abc"
	const disk = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	if got, err := parseInstanceDataDisk([]byte(`{"instanceId":"`+inst+`","poolPartuuid":"`+host+`"}`), inst, host); err != nil || got != "" {
		t.Fatalf("unbound failed: %q %v", got, err)
	}
	if got, err := parseInstanceDataDisk([]byte(`{"instanceId":"`+inst+`","poolPartuuid":"`+host+`","dataDiskId":"`+disk+`"}`), inst, host); err != nil || got != disk {
		t.Fatalf("bound failed: %q %v", got, err)
	}
	for _, bad := range []string{
		`{"instanceId":"` + inst + `","poolPartuuid":"wrong","dataDiskId":"` + disk + `"}`,
		`{"instanceId":"` + inst + `","poolPartuuid":"` + host + `","dataDiskId":"../evil"}`,
		`{"instanceId":"` + inst + `","poolPartuuid":"` + host + `","dataDiskId":"00000000000000000000000000000000"}`,
	} {
		if _, err := parseInstanceDataDisk([]byte(bad), inst, host); err == nil {
			t.Fatalf("accepted bad receipt %s", bad)
		}
	}
}

func TestPrepareEmptyDraftForBinding(t *testing.T) {
	dir := t.TempDir()
	for _, sub := range []string{"upper", "work"} {
		if err := os.Mkdir(filepath.Join(dir, sub), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := prepareEmptyDraftForBinding(dir); err != nil {
		t.Fatal(err)
	}
	if err := bindPersistentRoot(dir, "gen-1\n"); err != nil {
		t.Fatalf("expected fresh empty draft to bind cleanly: %v", err)
	}
	// Second boot with user content and existing matching root-binding succeeds.
	if err := os.Mkdir(filepath.Join(dir, "upper"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "upper", "marker.txt"), []byte("ok"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := prepareEmptyDraftForBinding(dir); err != nil {
		t.Fatal(err)
	}
	if err := bindPersistentRoot(dir, "gen-1\n"); err != nil {
		t.Fatalf("expected subsequent draft boot to verify binding: %v", err)
	}
	// Unbound draft with pre-existing non-empty upper must still be refused.
	unbound := t.TempDir()
	if err := os.Mkdir(filepath.Join(unbound, "upper"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(unbound, "upper", "orphan.txt"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := prepareEmptyDraftForBinding(unbound); err != nil {
		t.Fatal(err)
	}
	if err := bindPersistentRoot(unbound, "gen-1\n"); err == nil {
		t.Fatal("expected non-empty unbound draft upper to be refused")
	}
}

func TestWinCacheLoopOverlayAndExt4LostFoundBinding(t *testing.T) {
	choice := selection{instance: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", slot: "v0", mode: "persist"}
	loopUpperOpts := "rw,lowerdir=/run/cloudos-root/lower,upperdir=/run/cloudos-root/uppermnt/upper,workdir=/run/cloudos-root/uppermnt/work"
	if !shutdownOverlay(choice, loopUpperOpts) {
		t.Fatal("rejected valid WINCACHE loop uppermnt overlay")
	}
	choice.mode = "restore"
	if shutdownOverlay(choice, loopUpperOpts) {
		t.Fatal("accepted persist loop uppermnt in restore mode")
	}

	const inst = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const host = "10325476-0001-1234-8888-123456789abc"
	const cache = "10325476-0004-1234-8888-123456789abc"
	_, cp, err := parseInstanceReceiptStorage([]byte(`{"instanceId":"`+inst+`","poolPartuuid":"`+host+`","cachePartuuid":"`+cache+`"}`), inst, host)
	if err != nil || cp != cache {
		t.Fatalf("expected cachePartuuid %q, got %q err=%v", cache, cp, err)
	}
	if _, _, err := parseInstanceReceiptStorage([]byte(`{"instanceId":"`+inst+`","poolPartuuid":"`+host+`","cachePartuuid":"`+host+`"}`), inst, host); err == nil {
		t.Fatal("accepted cachePartuuid equal to host poolPartuuid")
	}

	// Fresh mkfs.ext4 root containing an empty lost+found directory binds cleanly.
	freshExt4 := t.TempDir()
	if err := os.Mkdir(filepath.Join(freshExt4, "lost+found"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := bindPersistentRoot(freshExt4, "gen-wincache\n"); err != nil {
		t.Fatalf("expected fresh ext4 with empty lost+found to bind: %v", err)
	}
}
