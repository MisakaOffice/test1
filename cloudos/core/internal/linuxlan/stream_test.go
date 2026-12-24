package linuxlan_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"clouddesktop/cloudos/core/internal/factorynative"
	"clouddesktop/cloudos/core/internal/imagebundle"
	"clouddesktop/cloudos/core/internal/imagerelease"
	"clouddesktop/cloudos/core/internal/linuxbundle"
	"clouddesktop/cloudos/core/internal/linuxlan"
	"clouddesktop/cloudos/core/internal/linuxstore"
)

func newBackend(t *testing.T, system string) *linuxlan.LinuxBackend {
	t.Helper()
	return &linuxlan.LinuxBackend{
		PoolDir: t.TempDir(), ScratchDir: t.TempDir(), SystemID: system, FreeBytes: 1 << 30,
		PoolPARTUUID: "11111111-1111-4111-8111-111111111111", FSUUID: "11111111-1111-4111-8111-222222222222",
	}
}

func seededBackend(t *testing.T, system string) *linuxlan.LinuxBackend {
	t.Helper()
	backend := newBackend(t, system)
	row := seedBackendPool(t, backend.PoolDir, backend.PoolPARTUUID, backend.FSUUID, system, strings.Repeat("a", 32), 0x33)
	backend.InstanceID = row.InstanceID
	return backend
}

func stageSource(scratch factorynative.DistributionScratch, source imagebundle.Source, name string) error {
	file, err := scratch.Root.Create(name)
	if err != nil {
		return err
	}
	_, err = io.CopyN(file, io.NewSectionReader(source.Reader, 0, source.Size), source.Size)
	return errors.Join(err, file.Close())
}

func remount(t *testing.T, dir *string) {
	t.Helper()
	next := filepath.Join(t.TempDir(), "mounted")
	if err := os.Rename(*dir, next); err != nil {
		t.Fatal(err)
	}
	*dir = next
}

func TestRemountAndPrefixedSystem(t *testing.T) {
	ctx := t.Context()
	sender := seededBackend(t, "linux-lab")
	receiver := newBackend(t, sender.SystemID)
	receiver.CacheDir, receiver.CachePARTUUID, receiver.CacheFreeBytes = t.TempDir(), "22222222-2222-4222-8222-111111111111", 1<<30
	err := sender.Export(ctx, func(manifest imagebundle.Manifest, sources imagebundle.ExportRequest) error {
		if manifest.SystemID != "linux-linux-lab" {
			t.Errorf("ambiguous domain: %s", manifest.SystemID)
		}
		preview, err := receiver.Preview(ctx, manifest)
		if err != nil || !preview.CanInstall {
			t.Fatalf("preview: %+v %v", preview, err)
		}
		remount(t, &receiver.ScratchDir)
		err = receiver.Stage(ctx, manifest, preview.Token, func(scratch factorynative.DistributionScratch) error {
			if filepath.Dir(scratch.Path) != receiver.ScratchDir || scratch.FreeBytes != receiver.CacheFreeBytes {
				t.Fatalf("stale scratch: %+v", scratch)
			}
			return stageSource(scratch, sources.V0, imagebundle.V0Filename)
		})
		if err != nil {
			return err
		}
		remount(t, &receiver.ScratchDir)
		rejected := errors.New("WINCACHE requires compatible initrd")
		receiver.ValidateSlot = func(context.Context, string, string, string) error { return rejected }
		if _, err := receiver.Install(ctx, manifest, preview.Token); !errors.Is(err, rejected) || receiver.InstanceID != "" {
			t.Fatalf("published unvalidated slot: %s %v", receiver.InstanceID, err)
		}
		validated := false
		receiver.ValidateSlot = func(_ context.Context, kernel, initrd, root string) error {
			if !strings.HasPrefix(kernel, receiver.PoolDir) || !strings.HasPrefix(initrd, receiver.PoolDir) || !strings.HasPrefix(root, receiver.CacheDir) {
				t.Fatalf("unexpected slot paths: %s, %s, %s", kernel, initrd, root)
			}
			validated = true
			return nil
		}
		if _, err := receiver.Install(ctx, manifest, preview.Token); err != nil {
			return err
		}
		if !validated {
			t.Fatal("missing WINCACHE validation")
		}
		remount(t, &receiver.PoolDir)
		remount(t, &receiver.CacheDir)
		if _, err := os.Stat(filepath.Join(receiver.CacheDir, "Linux-"+receiver.InstanceID, "v0", "root.ext4")); err != nil {
			t.Fatal(err)
		}
		state, err := receiver.Inspect(ctx)
		if err != nil || state.SystemID != manifest.SystemID || state.V0Digest != manifest.V0.SHA256 {
			t.Fatalf("changed identity: %+v %v", state, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestIndependentCacheBudgetAndDiscard(t *testing.T) {
	ctx := t.Context()
	receiver := newBackend(t, "lab")
	receiver.CacheDir, receiver.CachePARTUUID = t.TempDir(), "22222222-2222-4222-8222-111111111111"
	manifest := imagebundle.Manifest{Version: 1, SystemID: "linux-lab", V0: imagebundle.Member{Slot: imagebundle.SlotV0, Size: 32 << 20, SHA256: strings.Repeat("b", 64)}}
	for _, budget := range []struct {
		pool, cache uint64
		allow       bool
	}{{0, 1 << 30, false}, {1 << 30, 0, false}, {1 << 30, 1 << 20, false}, {4 << 20, 1 << 30, true}} {
		receiver.FreeBytes, receiver.CacheFreeBytes = budget.pool, budget.cache
		preview, err := receiver.Preview(ctx, manifest)
		if err != nil || preview.CanInstall != budget.allow {
			t.Errorf("budget %+v: %+v %v", budget, preview, err)
		}
		if budget.allow && preview.CanInstall {
			var stage string
			if err := receiver.Stage(ctx, manifest, preview.Token, func(scratch factorynative.DistributionScratch) error {
				stage = filepath.Base(scratch.Path)
				if scratch.FreeBytes != budget.cache {
					t.Fatalf("scratch free: %d", scratch.FreeBytes)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			remount(t, &receiver.ScratchDir)
			if err := receiver.Discard(ctx, manifest, preview.Token); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(receiver.ScratchDir, stage)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("stage not discarded: %v", err)
			}
		}
	}
}

func TestSinglePoolKnownZeroAndTamperedStage(t *testing.T) {
	ctx := t.Context()
	sender := seededBackend(t, "lab")
	receiver := newBackend(t, sender.SystemID)
	receiver.SpaceKnown, receiver.FreeBytes = true, 0
	err := sender.Export(ctx, func(image imagebundle.Manifest, sources imagebundle.ExportRequest) error {
		if preview, err := receiver.Preview(ctx, image); err != nil || preview.CanInstall || preview.FreeBytes != 0 {
			t.Fatalf("zero budget accepted: %+v %v", preview, err)
		}
		receiver.FreeBytes = 1 << 30
		preview, err := receiver.Preview(ctx, image)
		if err != nil || !preview.CanInstall {
			t.Fatalf("preview: %+v %v", preview, err)
		}
		err = receiver.Stage(ctx, image, preview.Token, func(scratch factorynative.DistributionScratch) error {
			if err := stageSource(scratch, sources.V0, imagebundle.V0Filename); err != nil {
				return err
			}
			file, err := scratch.Root.OpenFile(imagebundle.V0Filename, os.O_WRONLY, 0)
			if err != nil {
				return err
			}
			_, err = file.WriteAt([]byte{1}, sources.V0.Size-1)
			return errors.Join(err, file.Close())
		})
		if err != nil {
			return err
		}
		if _, err := receiver.Install(ctx, image, preview.Token); err == nil || receiver.InstanceID != "" {
			t.Fatal("accepted tampered wire padding")
		}
		return receiver.Discard(ctx, image, preview.Token)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestUbuntuLegacyFullAndV0OnlyUpgrade(t *testing.T) {
	ctx := t.Context()
	legacy := func(revision uint64) *linuxlan.LinuxBackend {
		t.Helper()
		backend := newBackend(t, "ubuntu")
		root, err := os.OpenRoot(backend.PoolDir)
		if err != nil {
			t.Fatal(err)
		}
		defer root.Close()
		var inputs []linuxbundle.Input
		for _, slot := range []string{"V0", "V1"} {
			if slot == "V1" && revision == 2 {
				break
			}
			for _, kind := range []string{"kernel", "initrd", "root.ext4"} {
				data := slot + kind
				inputs = append(inputs, linuxbundle.Input{Slot: slot, Kind: kind, Size: int64(len(data)), Reader: strings.NewReader(data)})
			}
		}
		bundle, err := os.CreateTemp(t.TempDir(), "ubuntu")
		if err != nil {
			t.Fatal(err)
		}
		defer bundle.Close()
		info, err := linuxbundle.Pack(ctx, bundle, linuxbundle.Raw, linuxbundle.Release{SystemID: backend.SystemID, LineageID: strings.Repeat("b", 32), Revision: revision, ParentSHA256: strings.Repeat("f", 64)}, inputs)
		if err != nil {
			t.Fatal(err)
		}
		length, err := bundle.Seek(0, io.SeekCurrent)
		if err != nil {
			t.Fatal(err)
		}
		row, err := linuxstore.Import(ctx, root, backend.PoolPARTUUID, backend.FSUUID, "Ubuntu", bundle, length, info.Digest, 1<<30)
		if err != nil {
			t.Fatal(err)
		}
		backend.InstanceID = row.InstanceID
		return backend
	}
	sender, existing, blank := legacy(3), legacy(2), newBackend(t, "ubuntu")
	blank.CacheDir, blank.CachePARTUUID, blank.CacheFreeBytes = t.TempDir(), "22222222-2222-4222-8222-111111111111", 1<<30
	blank.PrepareSlot = func(context.Context, string, string, string) error {
		return errors.New("sealed LAN slot cannot be re-prepared")
	}
	err := sender.Export(ctx, func(image imagebundle.Manifest, sources imagebundle.ExportRequest) error {
		for _, target := range []*linuxlan.LinuxBackend{existing, blank} {
			preview, err := target.Preview(ctx, image)
			if err != nil || !preview.CanInstall {
				t.Fatalf("legacy preview: %+v %v", preview, err)
			}
			err = target.Stage(ctx, image, preview.Token, func(scratch factorynative.DistributionScratch) error {
				if target == blank {
					if err := stageSource(scratch, sources.V0, imagebundle.V0Filename); err != nil {
						return err
					}
				}
				return stageSource(scratch, *sources.V1, imagebundle.V1Filename)
			})
			if err != nil {
				return err
			}
			receipt, err := target.Install(ctx, image, preview.Token)
			if err != nil || receipt.Revision != 3 {
				t.Fatalf("legacy install: %+v %v", receipt, err)
			}
			preview, err = target.Preview(ctx, image)
			if err != nil || !preview.CanInstall || preview.Action != "synced" {
				t.Fatalf("replay preview: %+v %v", preview, err)
			}
			if replay, err := target.Install(ctx, image, preview.Token); err != nil || replay != receipt {
				t.Fatalf("replay receipt: %+v %v", replay, err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestReleaseAncestrySurvivesReopen(t *testing.T) {
	ctx := t.Context()
	sender := seededBackend(t, "lab")
	root, err := os.OpenRoot(sender.PoolDir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	receiver := newBackend(t, sender.SystemID)
	receiver.CacheDir, receiver.CachePARTUUID, receiver.CacheFreeBytes = t.TempDir(), "22222222-2222-4222-8222-111111111111", 1<<30
	validated := 0
	receiver.ValidateSlot = func(context.Context, string, string, string) error {
		validated++
		return nil
	}
	transfer := func(target *linuxlan.LinuxBackend, action string) {
		t.Helper()
		err := sender.Export(ctx, func(image imagebundle.Manifest, sources imagebundle.ExportRequest) error {
			preview, err := target.Preview(ctx, image)
			if err != nil || !preview.CanInstall || preview.Action != action {
				t.Fatalf("want %s, got %+v %v", action, preview, err)
			}
			err = target.Stage(ctx, image, preview.Token, func(scratch factorynative.DistributionScratch) error {
				if action == "full" {
					if err := stageSource(scratch, sources.V0, imagebundle.V0Filename); err != nil {
						return err
					}
				} else if scratch.Sources == nil || scratch.Sources.V0.SHA256 != image.V0.SHA256 {
					t.Fatal("missing local V0")
				}
				if sources.V1 != nil {
					return stageSource(scratch, *sources.V1, imagebundle.V1Filename)
				}
				return nil
			})
			if err != nil {
				return err
			}
			if _, err = target.Install(ctx, image, preview.Token); err != nil {
				return err
			}
			state, err := target.Inspect(ctx)
			if err != nil || state.V0Digest != image.V0.SHA256 || image.V1 != nil && (state.Release == nil || !state.Release.Equal(*image.Release)) {
				t.Fatalf("installed history mismatch: %+v %v", state, err)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	transfer(receiver, "full")
	var prior *imagerelease.History
	for _, value := range []string{"second", "third", "fourth"} {
		if _, err := linuxstore.BeginDraft(root, sender.InstanceID); err != nil {
			t.Fatal(err)
		}
		if err := root.WriteFile(filepath.Join(sender.InstanceID, "draft", "upper", "revision"), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
		row, err := linuxstore.PublishDraft(ctx, root, sender.PoolDir, sender.InstanceID, linuxstore.TarRootMerger{}, 1<<30)
		if err != nil {
			t.Fatal(err)
		}
		if err := sender.Export(ctx, func(manifest imagebundle.Manifest, _ imagebundle.ExportRequest) error {
			head, ok := manifest.Release.Latest()
			if !ok || head.Revision != row.Revision || manifest.Release.Match(manifest.SystemID, manifest.V0.SHA256, manifest.V1.SHA256) != nil {
				t.Fatalf("bad release: %+v", head)
			}
			if prior != nil && imagerelease.Compare(*prior, *manifest.Release).Relation != imagerelease.Behind {
				t.Errorf("lost predecessor at revision %d", head.Revision)
			}
			if manifest.Release.Records[0].V1Digest != manifest.V0.SHA256 {
				t.Error("r1 must be anchored to the real base")
			}
			if row.Revision == 4 {
				fork := imagerelease.History{Records: manifest.Release.Records[:2]}
				fork, err = fork.Append(strings.Repeat("f", 64))
				if err != nil {
					t.Fatal(err)
				}
				fork, err = fork.Append(head.V1Digest)
				if err != nil {
					t.Fatal(err)
				}
				forged := manifest
				forged.Release = &fork
				if preview, err := receiver.Preview(ctx, forged); err != nil || preview.CanInstall || preview.Action != "conflict" {
					t.Fatalf("accepted fork: %+v %v", preview, err)
				}
			}
			prior = manifest.Release
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		sender = &linuxlan.LinuxBackend{PoolDir: sender.PoolDir, InstanceID: sender.InstanceID, SystemID: sender.SystemID, FreeBytes: 1 << 30}
		state, err := sender.Inspect(ctx)
		if err != nil || state.Release == nil || !state.Release.Equal(*prior) {
			t.Fatalf("head changed after reopen at revision %d: %v", row.Revision, err)
		}
		switch row.Revision {
		case 3:
			transfer(receiver, "v1-only")
			transfer(newBackend(t, sender.SystemID), "full")
		case 4:
			transfer(receiver, "delta")
		}
	}
	if validated != 3 {
		t.Fatalf("expected validation on full, v1-only and delta, got %d", validated)
	}
}

func TestBoundedSlotRoundTrip(t *testing.T) {
	ctx := t.Context()
	sender, receiver := newBackend(t, "lab"), newBackend(t, "lab")
	root, err := os.OpenRoot(sender.PoolDir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	large, err := os.CreateTemp(t.TempDir(), "root")
	if err != nil {
		t.Fatal(err)
	}
	defer large.Close()
	const size = 24 << 20
	if err := large.Truncate(size); err != nil {
		t.Fatal(err)
	}
	bundle, err := os.CreateTemp(t.TempDir(), "bundle")
	if err != nil {
		t.Fatal(err)
	}
	defer bundle.Close()
	info, err := linuxbundle.Pack(ctx, bundle, linuxbundle.Raw, linuxbundle.Release{SystemID: "lab", LineageID: strings.Repeat("a", 32), Revision: 1}, []linuxbundle.Input{
		{Slot: "V0", Kind: "kernel", Size: 3, Reader: strings.NewReader("abc")},
		{Slot: "V0", Kind: "initrd", Size: 3, Reader: strings.NewReader("def")},
		{Slot: "V0", Kind: "root.ext4", Size: size, Reader: large},
	})
	if err != nil {
		t.Fatal(err)
	}
	length, err := bundle.Seek(0, io.SeekCurrent)
	if err != nil {
		t.Fatal(err)
	}
	row, err := linuxstore.Import(ctx, root, sender.PoolPARTUUID, sender.FSUUID, "lab", bundle, length, info.Digest, 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	sender.InstanceID = row.InstanceID
	checkMemory := func(label string, run func() error) {
		t.Helper()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		if err := run(); err != nil {
			t.Fatal(err)
		}
		runtime.ReadMemStats(&after)
		allocated := after.TotalAlloc - before.TotalAlloc
		t.Logf("%s allocated %d bytes", label, allocated)
		if allocated > size/2 {
			t.Errorf("%s allocated %d bytes for %d byte root", label, allocated, size)
		}
	}
	checkMemory("inspect", func() error { _, err := sender.Inspect(ctx); return err })
	var manifest imagebundle.Manifest
	var token string
	checkMemory("export and stage", func() error {
		return sender.Export(ctx, func(image imagebundle.Manifest, sources imagebundle.ExportRequest) error {
			manifest = image
			view := sources.V0
			var crossing [10]byte
			if _, err := view.Reader.ReadAt(crossing[:], 4094); err != nil || string(crossing[:]) != "\x00\x00abcdef\x00\x00" {
				t.Fatalf("cross-boundary read: %q %v", crossing, err)
			}
			if count, err := view.Reader.ReadAt(crossing[:], view.Size-3); count != 3 || err != io.EOF || !bytes.Equal(crossing[:3], []byte{0, 0, 0}) {
				t.Fatalf("padding: %q %d %v", crossing, count, err)
			}
			hash := sha256.New()
			if _, err := io.CopyN(hash, io.NewSectionReader(view.Reader, 0, view.Size), view.Size); err != nil || hex.EncodeToString(hash.Sum(nil)) != image.V0.SHA256 {
				t.Fatalf("wire digest mismatch: %v", err)
			}
			preview, err := receiver.Preview(ctx, image)
			if err != nil || !preview.CanInstall {
				t.Fatalf("preview: %+v %v", preview, err)
			}
			token = preview.Token
			return receiver.Stage(ctx, image, token, func(scratch factorynative.DistributionScratch) error {
				return stageSource(scratch, view, imagebundle.V0Filename)
			})
		})
	})
	checkMemory("install", func() error { _, err := receiver.Install(ctx, manifest, token); return err })
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := receiver.Inspect(canceled); !errors.Is(err, context.Canceled) {
		t.Errorf("inspection ignored cancellation: %v", err)
	}
}
