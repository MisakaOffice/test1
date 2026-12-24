package layerstore

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestWithPublishedImageNeverSelectsRoleLayer(t *testing.T) {
	request, folder := seedStore(t, "native-test")
	request.Role = "admin"
	if _, err := run(context.Background(), "prepare", request, fakeQEMU); err != nil {
		t.Fatal(err)
	}
	request.NewVersion = "november"
	if _, err := run(context.Background(), "publish", request, fakeQEMU); err != nil {
		t.Fatal(err)
	}
	request.NewVersion = ""
	request.Version = ""
	wanted := errors.New("conversion failed")
	err := withPublishedImage(context.Background(), request, fakeQEMU, func(got PublishedImage) error {
		if got.Version != "november" || got.Path != filepath.Join(folder, "v-november.qcow2") || got.VirtualBytes == 0 {
			t.Fatalf("published image=%+v", got)
		}
		if _, err := run(context.Background(), "reset", request, fakeQEMU); !errors.Is(err, ErrBusy) {
			t.Fatalf("lock not held during conversion: %v", err)
		}
		return wanted
	})
	if !errors.Is(err, wanted) {
		t.Fatalf("got %v want %v", err, wanted)
	}
	request.Version = initialVersion
	if err := os.Remove(filepath.Join(folder, "v-initial.qcow2")); err != nil {
		t.Fatal(err)
	}
	if err := withPublishedImage(context.Background(), request, fakeQEMU, func(PublishedImage) error {
		t.Fatal("catalogued missing image silently fell back to base")
		return nil
	}); err == nil {
		t.Fatal("missing published image accepted")
	}
}
