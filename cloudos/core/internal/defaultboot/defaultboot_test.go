package defaultboot

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

const (
	instanceID = "0123456789abcdef0123456789abcdef"
	poolID     = "fedcba9876543210fedcba9876543210"
)

func TestRenderMatchesSelectorContract(t *testing.T) {
	rendered, err := Render(Config{
		Kind:       KindWindows,
		InstanceID: instanceID,
		PoolID:     poolID,
		Slot:       "v1",
		Mode:       ModePersist,
		Label:      "Windows 10",
	})
	if err != nil {
		t.Fatal(err)
	}
	body := "version=1\nkind=windows\ninstance=" + instanceID + "\npool=" + poolID + "\nslot=V1\nmode=persist\ntimeout_ms=3000\nlabel=Windows 10\n"
	digest := sha256.Sum256([]byte(body))
	want := body + "check=" + hex.EncodeToString(digest[:]) + "\n"
	if string(rendered) != want {
		t.Fatalf("rendered config differs:\n%s\nwant:\n%s", rendered, want)
	}
	parsed, err := Parse(rendered)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Kind != KindWindows || parsed.InstanceID != instanceID || parsed.PoolID != poolID || parsed.Slot != "v1" || parsed.Mode != ModePersist {
		t.Fatalf("unexpected parsed config: %+v", parsed)
	}
	path, err := parsed.WindowsLoaderPath()
	if err != nil || path != `\EFI\CloudOS\Instances\`+poolID+`\`+instanceID+`\bootmgfw.efi` {
		t.Fatalf("unexpected Windows loader path %q: %v", path, err)
	}
}

func TestLinuxConfigAndUTF8Label(t *testing.T) {
	cmdline := "boot=cloudos root=cloudos cloudos.host=c0d00512-6d4d-4fd1-8b00-182020261804 cloudos.instance=" + instanceID + " cloudos.slot=v0 cloudos.mode=restore ro"
	rendered, err := Render(Config{
		Kind:       KindLinux,
		InstanceID: instanceID,
		Slot:       "v0",
		Mode:       ModeRestore,
		Label:      "实验系统 Debian 12",
		Cmdline:    cmdline,
	})
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := Parse(rendered)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.PoolID != strings.Repeat("0", 32) || parsed.Label != "实验系统 Debian 12" || parsed.Cmdline != cmdline {
		t.Fatalf("unexpected Linux config: %+v", parsed)
	}
	menu, err := parsed.LinuxMenuID()
	if err != nil || menu != "cloudos-linux-"+instanceID+"-v0-restore" {
		t.Fatalf("unexpected Linux menu id %q: %v", menu, err)
	}
}

func TestParseRejectsTamperingAndWindowsRestore(t *testing.T) {
	rendered, err := Render(Config{
		Kind:       KindWindows,
		InstanceID: instanceID,
		PoolID:     poolID,
		Slot:       "v0",
		Mode:       ModePersist,
		Label:      "Windows",
	})
	if err != nil {
		t.Fatal(err)
	}
	corrupt := append([]byte(nil), rendered...)
	if corrupt[len(corrupt)-2] == '0' {
		corrupt[len(corrupt)-2] = '1'
	} else {
		corrupt[len(corrupt)-2] = '0'
	}
	if _, err := Parse(corrupt); err != ErrBadChecksum {
		t.Fatalf("expected checksum error, got %v", err)
	}
	if _, err := Render(Config{
		Kind:       KindWindows,
		InstanceID: instanceID,
		PoolID:     poolID,
		Slot:       "v0",
		Mode:       ModeRestore,
		Label:      "Windows",
	}); err == nil {
		t.Fatal("expected Windows restore direct boot to be rejected")
	}
}

func TestEnvBlockRoundTrip(t *testing.T) {
	block, err := EnvWith("skip", "1")
	if err != nil {
		t.Fatal(err)
	}
	if len(block) != EnvSize || block[EnvSize-1] != '#' {
		t.Fatal("unexpected environment block size or padding")
	}
	if value, ok := EnvValue(block[:], "skip"); !ok || value != "1" {
		t.Fatalf("unexpected skip value %q: %v", value, ok)
	}
	if _, err := EnvWith("skip", "line\nbreak"); err == nil {
		t.Fatal("expected newline rejection")
	}
	empty := EmptyEnv()
	if bytes.IndexByte(empty[len(EnvHeader):], '=') >= 0 {
		t.Fatal("empty env block must not contain variables")
	}
}
