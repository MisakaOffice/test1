package factorynative

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"clouddesktop/cloudos/core/internal/defaultboot"
)

func TestVerifyFactoryLinuxSelector(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cloudos-linux.env")
	empty := "# GRUB Environment Block\nnext_entry=\n" + strings.Repeat("#", 1024-len("# GRUB Environment Block\nnext_entry=\n"))
	if err := os.WriteFile(path, []byte(empty), 0600); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	err = verifyFactoryLinuxSelector(file)
	_ = file.Close()
	if err != nil {
		t.Fatalf("empty selector rejected: %v", err)
	}
	armedHead := "# GRUB Environment Block\nnext_entry=linux\n"
	armed := armedHead + strings.Repeat("#", 1024-len(armedHead))
	if err := os.WriteFile(path, []byte(armed), 0600); err != nil {
		t.Fatal(err)
	}
	file, err = os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	err = verifyFactoryLinuxSelector(file)
	_ = file.Close()
	if err == nil {
		t.Fatal("armed selector accepted as idle")
	}
}

func TestWriteESPFileAtomicReplacesContentWithoutTemporaryFiles(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := writeESPFileAtomic(root, "EFI/CloudOS/defaultboot.conf", []byte("old")); err != nil {
		t.Fatal(err)
	}
	if err := writeESPFileAtomic(root, "EFI/CloudOS/defaultboot.conf", []byte("new")); err != nil {
		t.Fatal(err)
	}
	data, err := root.ReadFile("EFI/CloudOS/defaultboot.conf")
	if err != nil || string(data) != "new" {
		t.Fatalf("data=%q err=%v", data, err)
	}
	entries, err := os.ReadDir(filepath.Join(root.Name(), "EFI", "CloudOS"))
	if err != nil || len(entries) != 1 || entries[0].Name() != "defaultboot.conf" {
		t.Fatalf("entries=%v err=%v", entries, err)
	}
}

func TestPruneStagedLinuxBootKeepsOnlyCurrentInstance(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	keep := strings.Repeat("a", 32)
	stale := strings.Repeat("b", 32)
	for _, id := range []string{keep, stale} {
		if err := root.MkdirAll("EFI/CloudOS/Instances/"+id+"/linux", 0700); err != nil {
			t.Fatal(err)
		}
		if err := writeESPFileAtomic(root, "EFI/CloudOS/Instances/"+id+"/linux/kernel", []byte(id)); err != nil {
			t.Fatal(err)
		}
	}
	if err := root.MkdirAll("EFI/CloudOS/Instances/notes", 0700); err != nil {
		t.Fatal(err)
	}
	if err := pruneStagedLinuxBoot(root, keep); err != nil {
		t.Fatal(err)
	}
	if data, err := root.ReadFile("EFI/CloudOS/Instances/" + keep + "/linux/kernel"); err != nil || string(data) != keep {
		t.Fatalf("current kernel data=%q err=%v", data, err)
	}
	if _, err := root.Lstat("EFI/CloudOS/Instances/" + stale + "/linux"); !os.IsNotExist(err) {
		t.Fatalf("stale Linux boot files remain: %v", err)
	}
	if _, err := root.Lstat("EFI/CloudOS/Instances/notes"); err != nil {
		t.Fatalf("unrelated directory removed: %v", err)
	}
}

func TestDefaultBootFileUpdateAndClearRemoveStagedLinuxFiles(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	keep := strings.Repeat("a", 32)
	stale := strings.Repeat("b", 32)
	for _, id := range []string{keep, stale} {
		if err := root.MkdirAll("EFI/CloudOS/Instances/"+id+"/linux", 0700); err != nil {
			t.Fatal(err)
		}
	}
	cfg := defaultboot.Config{
		Kind: defaultboot.KindLinux, InstanceID: keep, Slot: "v0",
		Mode: defaultboot.ModeRestore, TimeoutMS: defaultboot.DefaultTimeoutMS, Label: "Linux",
	}
	if err := writeDefaultBootFiles(root, cfg, []byte("config")); err != nil {
		t.Fatal(err)
	}
	if data, err := root.ReadFile(defaultboot.ConfRelativePath); err != nil || string(data) != "config" {
		t.Fatalf("config=%q err=%v", data, err)
	}
	if _, err := root.Lstat("EFI/CloudOS/Instances/" + keep + "/linux"); err != nil {
		t.Fatalf("current staged files removed: %v", err)
	}
	if _, err := root.Lstat("EFI/CloudOS/Instances/" + stale + "/linux"); !os.IsNotExist(err) {
		t.Fatalf("stale staged files remain: %v", err)
	}
	if err := clearDefaultBootFiles(root); err != nil {
		t.Fatal(err)
	}
	if _, err := root.Lstat(defaultboot.ConfRelativePath); !os.IsNotExist(err) {
		t.Fatalf("config remains: %v", err)
	}
	if _, err := root.Lstat("EFI/CloudOS/Instances/" + keep + "/linux"); !os.IsNotExist(err) {
		t.Fatalf("staged files remain after clear: %v", err)
	}
}

func TestUpdateDefaultBootLabelMatchesOnlyTargetInstance(t *testing.T) {
	const (
		current = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		other   = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	)
	cfg := defaultboot.Config{Kind: defaultboot.KindWindows, InstanceID: current, Label: "旧名称"}
	if next, changed := updateDefaultBootLabel(cfg, other, "新名称"); changed || next != cfg {
		t.Fatalf("unrelated instance changed: %#v", next)
	}
	next, changed := updateDefaultBootLabel(cfg, current, " 新名称 ")
	if !changed || next.Label != "新名称" || next.InstanceID != current || next.Kind != defaultboot.KindWindows {
		t.Fatalf("matching instance was not updated: %#v", next)
	}
	if _, changed := updateDefaultBootLabel(next, current, "新名称"); changed {
		t.Fatal("unchanged label rewrote configuration")
	}
	linuxSameID := cfg
	linuxSameID.Kind = defaultboot.KindLinux
	if next, changed := updateDefaultBootLabel(linuxSameID, current, "新名称"); changed || next != linuxSameID {
		t.Fatalf("Windows rename changed a Linux default boot with the same ID: %#v", next)
	}
}

func TestSameDefaultBootTargetRequiresKindAndInstance(t *testing.T) {
	const (
		current = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		other   = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	)
	if !sameDefaultBootTarget("windows", current, "windows", current) {
		t.Fatal("matching target was rejected")
	}
	if sameDefaultBootTarget("windows", current, "linux", current) {
		t.Fatal("same ID in another system pool matched")
	}
	if sameDefaultBootTarget("windows", current, "windows", other) {
		t.Fatal("different instance matched")
	}
}

func TestRetryBootESPWriteRetriesForegroundContention(t *testing.T) {
	attempts := 0
	err := retryBootESPWrite(t.Context(), func() error {
		attempts++
		if attempts == 1 {
			return syscall.EWOULDBLOCK
		}
		return nil
	}, func() bool { return false }, func() error {
		t.Fatal("unexpected prewarm yield")
		return nil
	}, 200*time.Millisecond, 300*time.Millisecond, 5*time.Millisecond)
	if err != nil || attempts != 2 {
		t.Fatalf("err=%v attempts=%d", err, attempts)
	}
}
