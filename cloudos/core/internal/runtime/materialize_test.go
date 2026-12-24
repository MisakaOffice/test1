package runtime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestRuntimeErrorIncludesStableCode(t *testing.T) {
	err := &RuntimeError{Code: ErrCodeNativeBootRequired, Message: "diskpart is unavailable"}
	if err.Error() != "native-boot-required: diskpart is unavailable" {
		t.Fatalf("Error() = %q", err.Error())
	}
}

func TestMaterializeRejectsLegacyFirmwareBeforePreflightOrWrites(t *testing.T) {
	previousPath := efiFirmwareSysPath
	efiFirmwareSysPath = filepath.Join(t.TempDir(), "missing-efi")
	t.Cleanup(func() { efiFirmwareSysPath = previousPath })
	image := filepath.Join(t.TempDir(), "system.qcow2")
	if err := os.WriteFile(image, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	imageTools := &imageFakeRunner{info: `{"format":"qcow2","virtual-size":512}`, check: `{}`}
	t.Cleanup(installImageCommandRunner(imageTools))
	diskTools := &diskFakeRunner{}
	previous := newDiskRunner
	newDiskRunner = func() commandRunner { return diskTools }
	t.Cleanup(func() { newDiskRunner = previous })
	for _, dry := range []bool{true, false} {
		_, err := MaterializeQCOW2(context.Background(), MaterializeRequest{ImagePath: image, TargetDisk: "/dev/test", ConfirmTargetDisk: "/dev/test", DryRun: dry, AllowDestructive: true})
		var reported *Error
		if !errors.As(err, &reported) || reported.Code != "uefi-unavailable" {
			t.Errorf("dry-run=%t: got %v, want uefi-unavailable", dry, err)
		}
	}
	if len(diskTools.calls) != 0 || len(imageTools.calls) != 0 {
		t.Fatalf("legacy firmware reached disk/image operations: %v / %v", diskTools.calls, imageTools.calls)
	}
}
