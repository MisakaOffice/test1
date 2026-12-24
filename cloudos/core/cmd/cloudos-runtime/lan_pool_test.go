package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"clouddesktop/cloudos/core/internal/disklayout"
	"clouddesktop/cloudos/core/internal/factorynative"
	"clouddesktop/cloudos/core/internal/imagebundle"
	"clouddesktop/cloudos/core/internal/lanservice"
	"clouddesktop/cloudos/core/internal/linuxbundle"
	"clouddesktop/cloudos/core/internal/linuxlan"
	"clouddesktop/cloudos/core/internal/linuxstore"
)

func TestLinuxLANPoolOnlyValidatesSealedSlots(t *testing.T) {
	pool := t.TempDir()
	adapter := newPoolLAN("new", func(_ context.Context, _ bool, use func(disklayout.LinuxPoolIdentity, string, int64, *linuxstore.CachePool) error) error {
		cache := &linuxstore.CachePool{PARTUUID: "cache", Dir: t.TempDir(), PrepareSlot: func(context.Context, string, string, string) error {
			t.Fatal("attempted to modify sealed initrd")
			return nil
		}}
		return use(disklayout.LinuxPoolIdentity{}, pool, 1<<30, cache)
	})
	if err := adapter.session(t.Context(), false, func(backend *linuxlan.LinuxBackend) error {
		if backend.PrepareSlot != nil || backend.ValidateSlot == nil {
			t.Fatal("expected read-only slot validation")
		}
		if backend.ValidateSlot(t.Context(), "", "", "") == nil {
			t.Fatal("accepted missing helpers and root")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if adapter.backend.ValidateSlot != nil {
		t.Fatal("retained session callback")
	}
}

func TestLinuxLANUsesDedicatedTransferRoot(t *testing.T) {
	systems, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer systems.Close()
	transfer, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer transfer.Close()
	adapter := newPoolLAN("new", func(_ context.Context, _ bool, use func(disklayout.LinuxPoolIdentity, string, int64, *linuxstore.CachePool) error) error {
		return use(disklayout.LinuxPoolIdentity{}, t.TempDir(), 1<<30, &linuxstore.CachePool{Root: systems, Transfer: transfer})
	})
	if err := adapter.session(t.Context(), true, func(*linuxlan.LinuxBackend) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := transfer.Stat(".lan-new"); err != nil {
		t.Fatal(err)
	}
	if _, err := systems.Stat(".lan-new"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("LAN state leaked into Systems")
	}
}

func TestLinuxLANPoolRouting(t *testing.T) {
	ctx := t.Context()
	identity := disklayout.LinuxPoolIdentity{CloudPARTUUID: "12345678-0000-4000-8000-111111111111", FSUUID: "12345678-0000-4000-8000-222222222222"}
	pool := func(dir string) linuxPoolSession {
		return func(ctx context.Context, write bool, use func(disklayout.LinuxPoolIdentity, string, int64, *linuxstore.CachePool) error) error {
			return use(identity, dir, 1<<30, nil)
		}
	}
	src, dst := t.TempDir(), t.TempDir()
	root, err := os.OpenRoot(src)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	var buf bytes.Buffer
	var inputs []linuxbundle.Input
	for _, kind := range []string{"kernel", "initrd", "root.ext4"} {
		inputs = append(inputs, linuxbundle.Input{Slot: "V0", Kind: kind, Size: 3, Reader: strings.NewReader("abc")})
	}
	info, err := linuxbundle.Pack(ctx, &buf, linuxbundle.Raw, linuxbundle.Release{SystemID: "ubuntu", LineageID: strings.Repeat("a", 32), Revision: 1}, inputs)
	if err != nil {
		t.Fatal(err)
	}
	row, err := linuxstore.Import(ctx, root, identity.CloudPARTUUID, identity.FSUUID, "Ubuntu", bytes.NewReader(buf.Bytes()), int64(buf.Len()), info.Digest, 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	sender, receiver := newPoolLAN(row.InstanceID, pool(src)), newPoolLAN("new", pool(dst))
	if st, err := receiver.Inspect(ctx); err != nil || !st.Empty || st.SystemID != lanservice.NewLinuxDestination {
		t.Fatal(st, err)
	}
	if _, err := receiver.Preview(ctx, imagebundle.Manifest{SystemID: "windows"}); err == nil {
		t.Fatal("accepted Windows into Linux pool")
	}
	if err := sender.Export(ctx, func(image imagebundle.Manifest, req imagebundle.ExportRequest) error {
		preview, err := receiver.Preview(ctx, image)
		if err != nil || !preview.CanInstall {
			t.Fatalf("%+v %v", preview, err)
		}
		err = receiver.Stage(ctx, image, preview.Token, func(scratch factorynative.DistributionScratch) error {
			file, err := scratch.Root.Create(imagebundle.V0Filename)
			if err != nil {
				return err
			}
			_, err = io.CopyN(file, io.NewSectionReader(req.V0.Reader, 0, req.V0.Size), req.V0.Size)
			return errors.Join(err, file.Close())
		})
		if err != nil {
			return err
		}
		receipt, err := receiver.Install(ctx, image, preview.Token)
		if err != nil || !receipt.Bootable || receipt.V0Digest != image.BaseIdentity() {
			t.Fatal(receipt, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if st, err := receiver.Inspect(ctx); err != nil || st.Empty || st.SystemID != "linux-ubuntu" {
		t.Fatal(st, err)
	}
	identity.FSUUID = "12345678-0000-4000-8000-333333333333"
	if _, err := receiver.Inspect(ctx); err == nil {
		t.Fatal("silently changed host")
	}
}
