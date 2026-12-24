package linuxstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"clouddesktop/cloudos/core/internal/linuximage"
)

type layoutFixture struct {
	mount, id, rootHelper, shutdownHelper string
	pool                                  *os.Root
	old                                   receipt
}

func layoutCheck(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func layoutInitrd(t *testing.T, slot string, root, shutdown []byte) []byte {
	t.Helper()
	var output bytes.Buffer
	extra := linuximage.ExtraInitrdFile{Name: "cloudos-ntfs3.ko", Data: []byte("driver-" + slot)}
	layoutCheck(t, linuximage.WriteDesktopInitrdWithExtras(&output, strings.NewReader("Ubuntu-"+slot), root, shutdown, []linuximage.ExtraInitrdFile{extra}))
	return output.Bytes()
}

func layoutHelpers(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	build := exec.CommandContext(t.Context(), "go", "build", "-trimpath", "-o", dir, "../../cmd/cloudos-linux-root", "../../cmd/cloudos-linux-shutdown")
	build.Env = append(os.Environ(), "GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=0")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build test helpers: %v: %s", err, output)
	}
	return dir
}

func newLayoutFixture(t *testing.T, helpers string, withSource bool) layoutFixture {
	t.Helper()
	mount := t.TempDir()
	poolDir := filepath.Join(mount, "cloudos-linux")
	layoutCheck(t, os.Mkdir(poolDir, 0700))
	pool, err := os.OpenRoot(poolDir)
	layoutCheck(t, err)
	t.Cleanup(func() { pool.Close() })
	_, cache := incrementalPool(t, true)
	row, _ := importIncrementalBase(t, pool, cache, 2)
	entry, err := loadReceipt(pool, row.InstanceID)
	layoutCheck(t, err)
	identity := `{"protocol":1,"diskGuid":"45e16bcb-3333-4111-9a11-100000000003","cloudPartuuid":"` + entry.Part + `","fsUuid":"` + entry.FS + `"}`
	layoutCheck(t, pool.WriteFile(".pool.json", []byte(identity+"\n"), 0600))
	if withSource {
		source, err := loadReceipt(pool, row.InstanceID)
		layoutCheck(t, err)
		entry.Source = &source.Manifest
	}
	entry.DefaultMode, entry.DefaultSlot = "persist", "v0"
	entry.DataDiskID = strings.Repeat("b", 32)
	entry.Ancestors = []string{strings.Repeat("c", 64)}
	for index, slot := range []string{"v0", "v1"} {
		name := row.InstanceID + "/" + slot + "/initrd"
		layoutCheck(t, pool.WriteFile(name, layoutInitrd(t, slot, []byte("old"), []byte("exit")), 0600))
		entry.Manifest.Members[3*index+1], err = measureStagedMember(pool, strings.ToUpper(slot), "initrd", name)
		layoutCheck(t, err)
	}
	layoutCheck(t, writeReceiptAtomic(pool, row.InstanceID, entry))
	entry, err = loadReceipt(pool, row.InstanceID)
	layoutCheck(t, err)
	return layoutFixture{mount, row.InstanceID, filepath.Join(helpers, "cloudos-linux-root"), filepath.Join(helpers, "cloudos-linux-shutdown"), pool, entry}
}

func TestUpgradeLayoutInitrdPublishesBothSlotsAndPreservesLineage(t *testing.T) {
	helpers := layoutHelpers(t)
	for _, withSource := range []bool{false, true} {
		fixture := newLayoutFixture(t, helpers, withSource)
		rootHelper, err := os.ReadFile(fixture.rootHelper)
		layoutCheck(t, err)
		shutdownHelper, err := os.ReadFile(fixture.shutdownHelper)
		layoutCheck(t, err)
		upgrade := func() Row {
			row, err := UpgradeLayoutInitrd(t.Context(), fixture.mount, fixture.id, fixture.rootHelper, fixture.shutdownHelper)
			layoutCheck(t, err)
			return row
		}
		row := upgrade()
		pool, old := fixture.pool, fixture.old
		next, err := loadReceipt(pool, fixture.id)
		layoutCheck(t, err)
		if next.Digest == old.Digest || !reflect.DeepEqual(row, next.row()) {
			t.Fatal("missing updated receipt")
		}
		backup, err := pool.OpenRoot(".layout-backup-" + fixture.id + "-" + old.Digest)
		layoutCheck(t, err)
		saved, err := loadReceipt(backup, fixture.id)
		layoutCheck(t, err)
		layoutCheck(t, backup.Close())
		if !reflect.DeepEqual(saved, old) {
			t.Fatal("backup did not preserve original receipt")
		}
		if old.Source == nil {
			old.Source = &saved.Manifest
		}
		for index, slot := range []string{"v0", "v1"} {
			name := fixture.id + "/" + slot + "/initrd"
			data, err := pool.ReadFile(name)
			layoutCheck(t, err)
			if !bytes.Equal(data, layoutInitrd(t, slot, rootHelper, shutdownHelper)) {
				t.Fatal("incorrect initrd", slot)
			}
			old.Manifest.Members[3*index+1], err = measureStagedMember(pool, strings.ToUpper(slot), "initrd", name)
			layoutCheck(t, err)
		}
		old.Digest = next.Digest
		if !reflect.DeepEqual(old, next) {
			t.Fatal("unrelated receipt fields changed")
		}
		before, err := pool.Stat(fixture.id)
		layoutCheck(t, err)
		if !reflect.DeepEqual(row, upgrade()) {
			t.Fatal("second run changed the manifest")
		}
		after, err := pool.Stat(fixture.id)
		layoutCheck(t, err)
		if !os.SameFile(before, after) {
			t.Fatal("replaced an up-to-date instance")
		}
	}
}

func TestUpgradeLayoutInitrdRefusesUnsafeOrPartialPublication(t *testing.T) {
	helpers := layoutHelpers(t)
	for _, scenario := range []string{"pending", "draft", "symlink", "hardlink", "kernel", "initrd", "unknown", "pool", "single", "backup", "cancel", "helper", "receipt", "unsafe-mode", "oversized-sidecar"} {
		t.Run(scenario, func(t *testing.T) {
			fixture := newLayoutFixture(t, helpers, false)
			pool, id := fixture.pool, fixture.id
			ctx := t.Context()
			switch scenario {
			case "pending":
				layoutCheck(t, pool.WriteFile(id+"/tx.json", []byte("{}"), 0600))
			case "draft":
				_, err := BeginDraft(pool, id)
				layoutCheck(t, err)
			case "symlink":
				layoutCheck(t, pool.Rename(id+"/v1", "other"))
				layoutCheck(t, pool.Symlink("../other", id+"/v1"))
			case "hardlink":
				layoutCheck(t, pool.Link(id+"/v1/initrd", "alias"))
			case "kernel", "initrd":
				file := id + "/v1/" + scenario
				data, err := pool.ReadFile(file)
				layoutCheck(t, err)
				data[0] ^= 1
				layoutCheck(t, pool.WriteFile(file, data, 0600))
			case "unknown":
				layoutCheck(t, pool.WriteFile(id+"/v1/other", []byte("must survive"), 0600))
			case "pool":
				layoutCheck(t, pool.WriteFile(".pool.json", []byte("{}"), 0600))
			case "oversized-sidecar":
				data, err := pool.ReadFile(".pool.json")
				layoutCheck(t, err)
				layoutCheck(t, pool.WriteFile(".pool.json", append(data, []byte(strings.Repeat(" ", 4096)+"{}")...), 0600))
			case "receipt":
				entry := fixture.old
				entry.Digest = strings.Repeat("0", 64)
				body, err := json.Marshal(entry)
				layoutCheck(t, err)
				layoutCheck(t, pool.WriteFile(id+"/instance.json", body, 0600))
			case "unsafe-mode":
				layoutCheck(t, pool.Chmod(id+"/v1/initrd", 0666))
			case "single":
				entry := fixture.old
				entry.CachePart = ""
				body, err := json.Marshal(entry)
				layoutCheck(t, err)
				layoutCheck(t, pool.WriteFile(id+"/instance.json", body, 0600))
			case "backup":
				layoutCheck(t, pool.Mkdir(".layout-backup-"+id+"-"+fixture.old.Digest, 0700))
			case "cancel":
				cancelled, cancel := context.WithCancel(ctx)
				cancel()
				ctx = cancelled
			case "helper":
				fixture.shutdownHelper = filepath.Join(fixture.mount, "empty")
				layoutCheck(t, os.WriteFile(fixture.shutdownHelper, nil, 0700))
			}
			before, err := pool.ReadFile(id + "/instance.json")
			layoutCheck(t, err)
			_, err = UpgradeLayoutInitrd(ctx, fixture.mount, id, fixture.rootHelper, fixture.shutdownHelper)
			if err == nil || scenario == "cancel" && !errors.Is(err, context.Canceled) {
				t.Fatalf("unexpected result: %v", err)
			}
			after, err := pool.ReadFile(id + "/instance.json")
			layoutCheck(t, err)
			initrd, err := pool.ReadFile(id + "/v0/initrd")
			layoutCheck(t, err)
			if !bytes.Equal(before, after) || !bytes.Equal(initrd, layoutInitrd(t, "v0", []byte("old"), []byte("exit"))) {
				t.Fatal("live receipt or V0 modified on rejection")
			}
		})
	}
}
