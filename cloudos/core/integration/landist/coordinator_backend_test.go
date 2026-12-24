package landist

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"clouddesktop/cloudos/core/internal/distchunk"
	"clouddesktop/cloudos/core/internal/factorynative"
	"clouddesktop/cloudos/core/internal/imagebundle"
	"clouddesktop/cloudos/core/internal/imagerelease"
	"clouddesktop/cloudos/core/internal/vhdx"
)

const fixtureSystem = "landist-fixture"
const fixtureSpace = 64 << 20

type fixtureBackend struct {
	mutex        sync.Mutex
	local        fixtureImage
	working      string
	exported     imagebundle.Manifest
	installed    factorynative.DistributionReceipt
	commits      int
	stageCalls   int
	draft        bool
	free         uint64
	beforeCommit func(context.Context) error
}

func makeFixtureBackend(t *testing.T, image fixtureImage) *fixtureBackend {
	t.Helper()
	localDir := t.TempDir()
	image.base = copyFixture(t, image.base, filepath.Join(localDir, imagebundle.V0Filename))
	image.child = copyFixture(t, image.child, filepath.Join(localDir, imagebundle.V1Filename))
	backend := &fixtureBackend{local: image, working: t.TempDir(), free: fixtureSpace}
	if image.base != "" {
		base := image.manifest.Sections[0]
		backend.exported = imagebundle.Manifest{Version: 1, SystemID: fixtureSystem, DefaultSlot: imagebundle.SlotV0,
			V0: fixtureMember(t, image.base, imagebundle.SlotV0, base, imagebundle.Alignment)}
		if image.child != "" {
			backend.exported.Version = imagebundle.Version
			backend.exported.V0.Offset = 512 << 10
			child := image.manifest.Sections[1]
			alignedBaseSize := (base.Size + imagebundle.Alignment - 1) &^ (imagebundle.Alignment - 1)
			member := fixtureMember(t, image.child, imagebundle.SlotV1, child, backend.exported.V0.Offset+alignedBaseSize)
			member.ParentDataGUID = backend.exported.V0.DataWriteGUID
			backend.exported.V1 = &member
			backend.exported.DefaultSlot = imagebundle.SlotV1
			backend.exported.Release = &image.history
		}
	}
	return backend
}

func copyFixture(t *testing.T, input, output string) string {
	t.Helper()
	if input == "" {
		return ""
	}
	data, err := os.ReadFile(input)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(output, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return output
}

func fixtureMember(t *testing.T, path string, slot imagebundle.Slot, section distchunk.Section, offset int64) imagebundle.Member {
	t.Helper()
	info := inspectFixture(t, path)
	return imagebundle.Member{Slot: slot, Offset: offset, Size: section.Size, SHA256: section.Digest.String(),
		VirtualSize: int64(info.VirtualDiskSize), VirtualDiskID: info.VirtualDiskID.String(),
		FileWriteGUID: info.FileWriteGUID.String(), DataWriteGUID: info.DataWriteGUID.String()}
}

func (backend *fixtureBackend) state() factorynative.DistributionState {
	state := factorynative.DistributionState{SystemID: fixtureSystem, Empty: backend.local.base == "", Draft: backend.draft,
		V0Digest: backend.exported.BaseIdentity(), Release: backend.exported.Release, Token: fmt.Sprintf("fixture-state-%d", backend.commits)}
	if backend.exported.V1 != nil {
		state.V1Digest = backend.exported.V1.SHA256
	}
	return state
}

func (backend *fixtureBackend) Inspect(ctx context.Context) (factorynative.DistributionState, error) {
	backend.mutex.Lock()
	defer backend.mutex.Unlock()
	return backend.state(), ctx.Err()
}

func (backend *fixtureBackend) sources() imagebundle.ExportRequest {
	request := imagebundle.ExportRequest{SystemID: fixtureSystem, DefaultSlot: backend.exported.DefaultSlot,
		V0:      imagebundle.Source{Path: backend.local.base, Size: backend.exported.V0.Size, SHA256: backend.exported.V0.SHA256},
		Release: backend.exported.Release}
	if backend.exported.V1 != nil {
		request.V1 = &imagebundle.Source{Path: backend.local.child, Size: backend.exported.V1.Size, SHA256: backend.exported.V1.SHA256}
	}
	return request
}

func withFixtureReaders(sources imagebundle.ExportRequest, use func(imagebundle.ExportRequest) error) error {
	base, err := os.Open(sources.V0.Path)
	if err != nil {
		return err
	}
	defer base.Close()
	sources.V0.Reader = base
	sources.V0.Path = ""
	if sources.V1 != nil {
		child, err := os.Open(sources.V1.Path)
		if err != nil {
			return err
		}
		defer child.Close()
		sources.V1.Reader = child
		sources.V1.Path = ""
	}
	return use(sources)
}

func (backend *fixtureBackend) Export(ctx context.Context, use func(imagebundle.Manifest, imagebundle.ExportRequest) error) error {
	backend.mutex.Lock()
	manifest, sources := backend.exported, backend.sources()
	backend.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if sources.V0.Path == "" || sources.V1 == nil {
		return errors.New("fixture has no exportable release")
	}
	return withFixtureReaders(sources, func(open imagebundle.ExportRequest) error { return use(manifest, open) })
}

func (backend *fixtureBackend) preview(manifest imagebundle.Manifest) factorynative.DistributionPreview {
	state := backend.state()
	preview := factorynative.DistributionPreview{State: state, Token: state.Token}
	if state.Draft || state.Pending {
		preview.Action = "busy"
	} else if !state.Empty && state.V0Digest != manifest.BaseIdentity() {
		preview.Action = "different-base"
	} else if state.Empty {
		preview.Action, preview.CanInstall = "full", true
	} else if state.Release == nil {
		preview.Action, preview.CanInstall = "v1", true
	} else if manifest.Release != nil {
		comparison := imagerelease.Compare(*state.Release, *manifest.Release)
		preview.Action, preview.Behind = string(comparison.Relation), comparison.Distance
		switch comparison.Relation {
		case imagerelease.Behind:
			preview.Action, preview.CanInstall = "delta", true
		case imagerelease.Same:
			preview.Action, preview.CanInstall = "synced", true
		}
	}
	return preview
}

func (backend *fixtureBackend) Preview(ctx context.Context, manifest imagebundle.Manifest) (factorynative.DistributionPreview, error) {
	backend.mutex.Lock()
	defer backend.mutex.Unlock()
	return backend.preview(manifest), ctx.Err()
}

func (backend *fixtureBackend) Stage(ctx context.Context, manifest imagebundle.Manifest, token string, use factorynative.DistributionUse) error {
	backend.mutex.Lock()
	preview, free := backend.preview(manifest), backend.free
	sources := backend.sources()
	backend.stageCalls++
	backend.mutex.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if !preview.CanInstall || token != preview.Token {
		return errors.New("fixture stage denied")
	}
	if free == 0 {
		return errors.New("fixture preview allowed, but scratch space is insufficient")
	}
	root, err := os.OpenRoot(backend.working)
	if err != nil {
		return err
	}
	defer root.Close()
	scratch := factorynative.DistributionScratch{Root: root, Path: backend.working, State: preview.State, FreeBytes: free}
	if preview.State.Empty {
		return use(scratch)
	}
	return withFixtureReaders(sources, func(open imagebundle.ExportRequest) error {
		scratch.Sources = &open
		return use(scratch)
	})
}

func (backend *fixtureBackend) Install(ctx context.Context, manifest imagebundle.Manifest, token string) (factorynative.DistributionReceipt, error) {
	if backend.beforeCommit != nil {
		if err := backend.beforeCommit(ctx); err != nil {
			return factorynative.DistributionReceipt{}, err
		}
	}
	backend.mutex.Lock()
	defer backend.mutex.Unlock()
	preview := backend.preview(manifest)
	if err := ctx.Err(); err != nil {
		return factorynative.DistributionReceipt{}, err
	}
	if manifest.V1 == nil || manifest.Release == nil || !preview.CanInstall || preview.Token != token {
		return factorynative.DistributionReceipt{}, errors.New("fixture install denied")
	}
	head, ok := manifest.Release.Latest()
	if !ok {
		return factorynative.DistributionReceipt{}, errors.New("fixture release missing head")
	}
	basePath, childPath := backend.local.base, backend.local.child
	if preview.State.Empty {
		basePath = filepath.Join(backend.working, imagebundle.V0Filename)
	}
	if preview.Action != "synced" {
		childPath = filepath.Join(backend.working, imagebundle.V1Filename)
	}
	installedManifest := manifest
	if !preview.State.Empty {
		installedManifest.V0 = backend.exported.V0
	}
	if err := checkFixtureImages(basePath, childPath, installedManifest); err != nil {
		return factorynative.DistributionReceipt{}, err
	}
	if preview.Action != "synced" {
		backend.local.base, backend.local.child = basePath, childPath
		backend.exported = installedManifest
		backend.commits++
	}
	manifestIdentity, err := json.Marshal([]any{"cloudos/distribution-manifest/v1", manifest})
	if err != nil {
		return factorynative.DistributionReceipt{}, err
	}
	backend.installed = factorynative.DistributionReceipt{SystemID: fixtureSystem, ReleaseID: head.ID, Revision: head.Revision,
		ManifestHash: distchunk.Sum(manifestIdentity).String(),
		V0Digest:     manifest.BaseIdentity(), V1Digest: manifest.V1.SHA256, Bootable: true}
	return backend.installed, nil
}

func checkFixtureImages(basePath, childPath string, manifest imagebundle.Manifest) error {
	for path, want := range map[string]string{basePath: manifest.V0.SHA256, childPath: manifest.V1.SHA256} {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if distchunk.Sum(data).String() != want {
			return errors.New("staged fixture did not match approved digest")
		}
	}
	return vhdx.VerifyChild(basePath, childPath)
}

func (backend *fixtureBackend) Register(context.Context, string, *imagerelease.History) error {
	return errors.New("pre-registered synthetic fixture; unexpected registration")
}
