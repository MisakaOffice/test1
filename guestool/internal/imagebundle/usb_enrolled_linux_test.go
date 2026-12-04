package imagebundle_test

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"clouddesktop/guestool/internal/imagebundle"
	cloudruntime "clouddesktop/guestool/internal/runtime"
	"clouddesktop/guestool/internal/vhdx"
)

func TestDisposableUSBPortableRoundTrip(t *testing.T) {
	filesystem := os.Getenv("CLOUDOS_TEST_DUMMY_USB_FS")
	if filesystem == "" {
		t.Skip("requires a private file-backed dummy_hcd USB gadget")
	}
	ctx := t.Context()
	devices, err := cloudruntime.ListPortableDevices(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var selected string
	for _, device := range devices {
		if device.Label != "COSPORTQA" || device.Filesystem != filesystem || device.SizeBytes != 96<<20 {
			continue
		}
		path, err := filepath.EvalSymlinks("/sys/class/block/" + filepath.Base(device.Path))
		if err != nil || !strings.Contains(path, "/dummy_hcd.") || selected != "" {
			t.Fatal("not a unique disposable dummy_hcd disk", path, err)
		}
		selected = device.ID
	}
	if selected == "" {
		t.Fatalf("missing disposable %s volume: %+v", filesystem, devices)
	}
	if os.Getenv("CLOUDOS_TEST_USB_HIBERNATED") == "1" {
		wrote := false
		err := cloudruntime.WithPortableOutput(ctx, selected, "Rejected.cloudos.qcow2", 1<<20, func(string) error { wrote = true; return nil })
		var refusal *cloudruntime.Error
		if wrote || !errors.As(err, &refusal) || refusal.Code != "portable-media-ntfs-unsafe" {
			t.Fatalf("hibernated volume was not rejected at preflight: %v (writer called: %t)", err, wrote)
		}
		return
	}
	dir := t.TempDir()
	base := imagebundle.NewTestBase(t, dir)
	child := filepath.Join(dir, "version-1.vhdx")
	if _, err := vhdx.CreateDifferencing(base, child, vhdx.DiffOptions{AbsoluteWin32Path: `W:\CloudOS\Boot\base.vhdx`}); err != nil {
		t.Fatal(err)
	}
	imagebundle.AddTestPayload(t, child)
	options := imagebundle.TestQEMUOptionsForUSB(t)
	const name = "Dummy-USB.cloudos.qcow2"
	var wanted imagebundle.Manifest
	err = cloudruntime.WithPortableOutput(ctx, selected, name, 30<<20, func(dest string) error {
		var err error
		wanted, err = imagebundle.Export(ctx, dest, imagebundle.ExportRequest{SystemID: "win10-ltsc", DefaultSlot: imagebundle.SlotV1, V0: imagebundle.Source{Path: base}, V1: &imagebundle.Source{Path: child}, Options: options})
		return err
	})
	if err != nil {
		t.Fatal("write", filesystem, err)
	}
	files, err := cloudruntime.ListPortableFiles(ctx, selected)
	if err != nil || len(files) != 1 || files[0].Name != name {
		t.Fatal("remount and list", files, err)
	}
	err = cloudruntime.WithPortableInput(ctx, selected, name, func(reader io.ReaderAt, size int64) error {
		source := imagebundle.Source{Reader: reader, Size: size}
		got, err := imagebundle.Preview(ctx, source, options)
		if err != nil || !reflect.DeepEqual(wanted, got) {
			return errors.Join(errors.New("unexpected preview"), err)
		}
		var parentBytes, childBytes bytes.Buffer
		if err := imagebundle.ExtractTo(ctx, source, got, &parentBytes, &childBytes, options); err != nil {
			return err
		}
		originalParent, err := os.ReadFile(base)
		if err != nil {
			return err
		}
		originalChild, err := os.ReadFile(child)
		if err != nil {
			return err
		}
		if !bytes.Equal(parentBytes.Bytes(), originalParent) || !bytes.Equal(childBytes.Bytes(), originalChild) {
			return errors.New("restored VHDX bytes differ from the exported pair")
		}
		return nil
	})
	if err != nil {
		t.Fatal("read", filesystem, err)
	}
}
