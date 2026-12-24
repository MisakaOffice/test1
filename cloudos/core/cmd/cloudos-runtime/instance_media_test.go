package main

import (
	"context"
	"strings"
	"testing"

	"clouddesktop/cloudos/core/internal/imagebundle"
	"clouddesktop/cloudos/core/internal/systemcatalog"
)

func TestWindowsMediaRejectsLostBootPreparation(t *testing.T) {
	media := windowsMediaImport{device: "usb", file: "win", name: "Windows", source: imagebundle.Source{Size: 1024}}
	prepare := func(string, string, string) ([]systemcatalog.Artifact, error) {
		t.Fatal("preview must not prepare boot files")
		return nil, nil
	}
	ctx := context.Background()
	catalog := systemcatalog.Catalog{}
	preview, err := media.inPool(ctx, "pool-preview", "", catalog, prepare, "same note")
	if err != nil || preview["storageOnly"] != false {
		t.Fatalf("prepared preview: %v, %v", preview, err)
	}
	stored, err := media.inPool(ctx, "pool-preview", "", catalog, nil, "same note")
	if err != nil || stored["storageOnly"] != true || stored["token"] == preview["token"] {
		t.Fatalf("storage preview: %v, %v", stored, err)
	}
	if _, err := media.inPool(ctx, "pool-add", preview["token"].(string), catalog, nil, "same note"); err == nil || !strings.Contains(err.Error(), "重新预览") {
		t.Fatalf("lost preparation must require another preview: %v", err)
	}
}
