package factorynative

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"clouddesktop/cloudos/core/internal/disklayout"
	"clouddesktop/cloudos/core/internal/linuxbundle"
	"clouddesktop/cloudos/core/internal/linuxstore"
)

func TestLinuxLANPoolRejectsInvalidCalls(t *testing.T) {
	if err := WithLinuxLANPool(t.Context(), true, nil); err == nil {
		t.Fatal("accepted missing callback")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := WithLinuxLANPool(ctx, false, func(disklayout.LinuxPoolIdentity, string, int64, *linuxstore.CachePool) error {
		t.Fatal("called after cancellation")
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestP3RecoveryRejectsConflictingCacheTombstone(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	cache, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer cache.Close()
	id := strings.Repeat("a", 32)
	if err := root.Mkdir(".deleting-"+id, 0700); err != nil {
		t.Fatal(err)
	}
	if err := cache.Mkdir("Linux-"+id, 0700); err != nil {
		t.Fatal(err)
	}
	if err := prepareP3Pool(t.Context(), root, &linuxstore.CachePool{Root: cache}, true); err == nil {
		t.Error("accepted P3 tombstone with a live cache directory")
	}
	if _, err := cache.Stat("Linux-" + id); err != nil {
		t.Fatal("removed live cache directory", err)
	}
}

func TestP3RecoveryInterruptedDelete(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	var data bytes.Buffer
	var inputs []linuxbundle.Input
	for _, kind := range []string{"kernel", "initrd", "root.ext4"} {
		inputs = append(inputs, linuxbundle.Input{Slot: "V0", Kind: kind, Size: int64(len(kind)), Reader: strings.NewReader(kind)})
	}
	info, err := linuxbundle.Pack(t.Context(), &data, linuxbundle.Raw, linuxbundle.Release{SystemID: "debian", LineageID: strings.Repeat("a", 32), Revision: 1}, inputs)
	if err != nil {
		t.Fatal(err)
	}
	row, err := linuxstore.Import(t.Context(), root, "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee", "12345678-1234-1234-1234-123456789abc", "Debian", bytes.NewReader(data.Bytes()), int64(data.Len()), info.Digest, 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	tombstone := ".deleting-" + row.InstanceID
	if err := root.Rename(row.InstanceID, tombstone); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := prepareP3Pool(t.Context(), root, nil, true); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := root.Stat(tombstone); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

func TestP3RecoveryOnlyCleansOwnedStagingOnWrite(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	stage := ".import-" + strings.Repeat("a", 32)
	if err := root.Mkdir(stage, 0700); err != nil {
		t.Fatal(err)
	}
	if err := prepareP3Pool(t.Context(), root, nil, false); err != nil {
		t.Fatal(err)
	}
	if _, err := root.Stat(stage); err != nil {
		t.Fatal("read-only access removed staging", err)
	}
	if err := root.Mkdir(".import-unrelated", 0700); err != nil {
		t.Fatal(err)
	}
	if err := prepareP3Pool(t.Context(), root, nil, true); err == nil {
		t.Fatal("accepted ambiguous staging")
	}
	if err := root.Remove(".import-unrelated"); err != nil {
		t.Fatal(err)
	}
	if err := prepareP3Pool(t.Context(), root, nil, true); err != nil {
		t.Fatal(err)
	}
	if _, err := root.Stat(stage); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("staging not recovered", err)
	}
}
