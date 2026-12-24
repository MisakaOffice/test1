package factorynative

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"clouddesktop/cloudos/core/internal/baseline"
	"clouddesktop/cloudos/core/internal/imagebundle"
)

type portableSession struct {
	store   versionStorage
	engine  *baseline.Engine
	catalog baseline.Catalog
}

func withPortableCatalog[T any](ctx context.Context, system string, action func(portableSession) (T, error)) (T, error) {
	var zero T
	if os.Getuid() != 0 || os.Geteuid() != 0 {
		return zero, errors.New("system image maintenance requires root")
	}
	registered, err := loadProfile()
	if err != nil {
		return zero, err
	}
	if registered.systemID != system {
		return zero, errors.New("unexpected registered system")
	}
	host := linuxHost{registered}
	return withNativeLock(ctx, registered, func() (T, error) { return openPortableSession(ctx, host, false, action) })
}

func openPortableSession[T any](ctx context.Context, host linuxHost, allowPending bool, action func(portableSession) (T, error)) (T, error) {
	var zero T
	registered := host.registered
	if err := requireNoBlankIntent(); err != nil {
		return zero, err
	}
	state, err := host.identify(ctx)
	if err != nil {
		return zero, err
	}
	root, err := openSealDir(state.disk, false)
	if err != nil {
		return zero, err
	}
	defer root.Close()
	seal, generation, err := readSeal(root)
	if err != nil {
		return zero, err
	}
	if err = seal.checkDeployment(registered, state.disk); err != nil {
		return zero, err
	}
	key, err := versionCatalogKey(root, false)
	if err != nil {
		return zero, err
	}
	engine, err := baseline.Open(root, baseline.Binding{Installation: seal.Machine + ":" + seal.Disk, SealGeneration: generation}, key, registered.systemID)
	if err != nil {
		return zero, err
	}
	catalog, err := engine.Load()
	if err != nil {
		return zero, err
	}
	if catalog.Pending != nil && !allowPending {
		return zero, baseline.ErrPending
	}
	if catalog.IsLegacy() {
		return zero, baseline.ErrMigrationRequired
	}
	return action(portableSession{versionStorage{host: host, state: state, seal: seal}, engine, catalog})
}

func PortableExport(ctx context.Context, system string, use func(imagebundle.ExportRequest) error) error {
	_, err := withPortableCatalog(ctx, system, func(session portableSession) (bool, error) {
		return true, session.withPublished(ctx, false, nil, use)
	})
	return err
}

func (session portableSession) publishedPreflight(ctx context.Context) ([]baseline.Version, versionPreflight, error) {
	catalog, store := session.catalog, session.store
	base, ok := catalog.SlotVersion(baseline.V0)
	if !ok {
		return nil, versionPreflight{}, baseline.ErrInvalid
	}
	path := []baseline.Version{base}
	if child, ok := catalog.SlotVersion(baseline.V1); ok {
		path = append(path, child)
	}
	top := path[len(path)-1]
	check := newVersionPreflight()
	for _, v := range path {
		if err := store.observe(ctx, check, v.ID.ImageName(), v.Image.FileID); err != nil {
			return nil, check, err
		}
	}
	if err := store.observe(ctx, check, top.ID.TemplateName(), top.Template.FileID); err != nil {
		return nil, check, err
	}
	return path, check, nil
}

func (session portableSession) publishedSources(ctx context.Context, mount versionMount, path []baseline.Version, check versionPreflight, use func(imagebundle.ExportRequest) error) (resultErr error) {
	store, catalog := session.store, session.catalog
	top := path[len(path)-1]
	if err := store.checkChain(ctx, mount, check, path, top.ID.TemplateName(), top.ID.TemplateName(), false, false, false); err != nil {
		return err
	}
	req := imagebundle.ExportRequest{SystemID: store.host.registered.systemID, DefaultSlot: imagebundle.Slot(catalog.LatestSlot())}
	if catalog.Release != nil {
		release := catalog.ReleaseHistory()
		req.Release = &release
	}
	for _, v := range path {
		object, err := check.open(mount, v.ID.ImageName())
		if err != nil {
			return err
		}
		defer func() { resultErr = errors.Join(resultErr, object.stable(mount), object.file.Close()) }()
		source := imagebundle.Source{Reader: io.NewSectionReader(object.file, 0, object.info.Size()), Size: object.info.Size(), SHA256: hex.EncodeToString(v.Image.ContentDigest[:])}
		if v.ID == 0 {
			req.V0 = source
		} else {
			req.V1 = &source
		}
	}
	return use(req)
}

func (session portableSession) withPublished(ctx context.Context, write bool, setup func(versionMount) error, use func(imagebundle.ExportRequest) error) error {
	path, check, err := session.publishedPreflight(ctx)
	if err != nil {
		return err
	}
	err = session.store.mount(ctx, write, true, func(mount versionMount) error {
		if setup != nil {
			if err := setup(mount); err != nil {
				return err
			}
		}
		return session.publishedSources(ctx, mount, path, check, use)
	})
	if err != nil {
		return err
	}
	return session.store.confirmReferences(ctx, check)
}

func portableImportRequest(m imagebundle.Manifest) (baseline.ImportRequest, error) {
	req := baseline.ImportRequest{Default: baseline.Slot(m.DefaultSlot), AllowDropV1: m.V1 == nil, Release: m.Release}
	if m.Release != nil {
		if m.V1 == nil {
			return req, errors.New("release metadata requires V1")
		}
		if err := matchManifestRelease(m); err != nil {
			return req, err
		}
	}
	digests := []struct {
		text   string
		digest *[32]byte
	}{{m.BaseIdentity(), &req.BaseDigest}}
	if m.V1 != nil {
		digests = append(digests, struct {
			text   string
			digest *[32]byte
		}{m.V1.SHA256, &req.ImageDigest})
	}
	for _, pair := range digests {
		hash, err := hex.DecodeString(pair.text)
		if err != nil || len(hash) != sha256.Size {
			return req, errors.New("映像包摘要无效")
		}
		copy(pair.digest[:], hash)
	}
	return req, nil
}

func portablePreview(session portableSession, m imagebundle.Manifest, selection string) PortablePreview {
	preview := PortablePreview{SystemID: m.SystemID, Slots: []string{"V0"}, DefaultSlot: string(m.DefaultSlot), SizeBytes: m.V0.Size, Token: bindPortablePreview(session.catalog, m, selection)}
	if m.V1 != nil {
		preview.Slots = append(preview.Slots, "V1")
		preview.SizeBytes += m.V1.Size
	}
	if m.SystemID != session.store.host.registered.systemID {
		preview.Reason = "系统标识不同；不能把外来系统作为现有系统的更新"
		return preview
	}
	req, err := portableImportRequest(m)
	if err == nil {
		_, err = session.engine.PlanImport(req)
	}
	if err != nil {
		preview.Reason = err.Error()
		return preview
	}
	preview.CanInstall = true
	return preview
}

func PreviewPortableInstall(ctx context.Context, system, selection string, m imagebundle.Manifest) (PortablePreview, error) {
	return withPortableCatalog(ctx, system, func(session portableSession) (PortablePreview, error) {
		return portablePreview(session, m, selection), nil
	})
}

func InstallPortable(ctx context.Context, system, selection, token string, m imagebundle.Manifest, fill PortableFill) error {
	_, err := withPortableCatalog(ctx, system, func(session portableSession) (bool, error) {
		view := portablePreview(session, m, selection)
		if !view.CanInstall {
			return false, errors.New(view.Reason)
		}
		if token != view.Token {
			return false, errors.New("映像包或本机目录已改变，请重新预览")
		}
		if err := session.store.host.inspectESP(ctx, session.store.state); err != nil {
			return false, err
		}
		req, err := portableImportRequest(m)
		if err != nil {
			return false, err
		}
		return false, session.install(ctx, m, req, fill)
	})
	return err
}

func (session portableSession) install(ctx context.Context, manifest imagebundle.Manifest, req baseline.ImportRequest, fill PortableFill) error {
	return session.installCandidate(ctx, manifest, req, fill, nil, nil)
}

func (session portableSession) installCandidate(ctx context.Context, manifest imagebundle.Manifest, req baseline.ImportRequest, fill PortableFill, promote func(versionMount, string) error, restore func(context.Context, versionMount, baseline.Plan) error) error {
	store, catalog, engine := session.store, session.catalog, session.engine
	base, ok := catalog.SlotVersion(baseline.V0)
	if !ok {
		return baseline.ErrInvalid
	}
	path := []baseline.Version{base}
	check := newVersionPreflight()
	for _, item := range []struct{ name, id string }{{base.ID.ImageName(), base.Image.FileID}, {base.ID.TemplateName(), base.Template.FileID}} {
		if err := store.observe(ctx, check, item.name, item.id); err != nil {
			return err
		}
	}
	if active := catalog.Active; active != nil {
		if err := store.observe(ctx, check, activeName, active.FileID); err != nil {
			return err
		}
	}
	plan, err := engine.PlanImport(req)
	if err != nil {
		return err
	}
	var evidence baseline.Evidence
	var imageProof, templateProof mountedArtifact
	if active := catalog.Active; active != nil {
		evidence.ActiveFileID = active.FileID
	}
	if err := store.mount(ctx, false, true, func(mount versionMount) error {
		if err := store.checkChain(ctx, mount, check, path, blankName, blankName, true, false, false); err != nil {
			return err
		}
		if manifest.V1 == nil {
			return nil
		}
		if err := errors.Join(absentVersionFile(mount.boot, plan.Version.ImageName()), absentVersionFile(mount.boot, plan.Version.TemplateName())); err != nil {
			return err
		}
		required := uint64(manifest.V0.VirtualSize)
		if promote == nil {
			required += uint64(manifest.V1.Size)
		}
		return mount.checkSpace(required)
	}); err != nil {
		return err
	}
	if manifest.V1 == nil {
		if err := fill(io.Discard, nil); err != nil {
			return err
		}
	}
	if err = store.confirmReferences(ctx, check); err != nil {
		return err
	}
	tx, err := engine.PrepareImport(req)
	if err != nil {
		return err
	}
	if tx.Plan != plan {
		return baseline.ErrPending
	}
	rollback := func() error { return session.abortImport(ctx, tx, check, restore) }
	abort := func(cause error) error { return errors.Join(cause, rollback()) }
	if manifest.V1 != nil {
		var imageInode, templateInode uint64
		err = store.mount(ctx, true, true, func(mount versionMount) (result error) {
			name := plan.Version.ImageName()
			if promote != nil {
				if err := promote(mount, name); err != nil {
					return err
				}
			} else {
				image, err := mount.boot.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
				if err != nil {
					return err
				}
				writeErr := fill(io.Discard, image)
				err = errors.Join(writeErr, image.Sync(), image.Close())
				if err != nil {
					return err
				}
				if err = syncFactoryDir(mount.boot); err != nil {
					return err
				}
			}
			imageProof, templateProof, err = store.freeze(ctx, mount, check, path, name, plan.Version.TemplateName())
			if err != nil {
				return err
			}
			if imageProof.full != req.ImageDigest {
				return errors.New("导入的 V1 摘要与预览不一致")
			}
			imageInode, templateInode = imageProof.proof.Reference, templateProof.proof.Reference
			return nil
		})
		if err != nil {
			return abort(err)
		}
		imageRef, err := store.reference(ctx, plan.Version.ImageName(), imageInode)
		if err != nil {
			return abort(err)
		}
		templateRef, err := store.reference(ctx, plan.Version.TemplateName(), templateInode)
		if err != nil {
			return abort(err)
		}
		evidence.Image, evidence.Template = imageProof.bind(imageRef), templateProof.bind(templateRef)
		next := baseline.Version{ID: plan.Version, Parent: 0, Image: evidence.Image, Template: evidence.Template}
		check.refs[next.ID.ImageName()] = imageRef
		check.refs[next.ID.TemplateName()] = templateRef
		err = store.mount(ctx, false, true, func(mount versionMount) error {
			return store.checkChain(ctx, mount, check, append(path, next), next.ID.TemplateName(), next.ID.TemplateName(), true, true, true)
		})
		if err != nil {
			return abort(err)
		}
	}
	if err := store.confirmReferences(ctx, check); err != nil {
		return abort(err)
	}
	return finishPortableImport(ctx, func(ctx context.Context) error {
		return store.host.recheck(ctx, store.state)
	}, rollback, func() error { return engine.Commit(tx, evidence) })
}

func finishPortableImport(ctx context.Context, recheck func(context.Context) error, rollback, commit func() error) error {
	recheckErr := recheck(ctx)
	if cancelErr := ctx.Err(); cancelErr != nil {
		cause := errors.Join(cancelErr, recheckErr)
		if err := rollback(); err != nil {
			return errors.Join(baseline.ErrPending, fmt.Errorf("portable import was not committed; rollback is unconfirmed after %v: %w", cause, err))
		}
		return cause
	}
	if recheckErr != nil {
		return errors.Join(baseline.ErrPending, recheckErr)
	}
	if err := commit(); err != nil {
		return fmt.Errorf("portable import commit outcome is unconfirmed: %w", err)
	}
	return nil
}

func (session portableSession) abortImport(ctx context.Context, tx baseline.Transaction, check versionPreflight, restore func(context.Context, versionMount, baseline.Plan) error) error {
	if tx.Plan.Version != 0 {
		delete(check.refs, tx.Plan.Version.ImageName())
		delete(check.refs, tx.Plan.Version.TemplateName())
	}
	return session.engine.Abort(tx, func(cat baseline.Catalog, actual baseline.Transaction) error {
		if actual != tx || cat.Revision != session.catalog.Revision {
			return baseline.ErrStale
		}
		clean, stop := context.WithTimeout(context.WithoutCancel(ctx), 45*time.Second)
		defer stop()
		if err := session.store.host.recheck(clean, session.store.state); err != nil {
			return err
		}
		if restore != nil {
			if err := session.store.mount(clean, true, true, func(mount versionMount) error { return restore(clean, mount, tx.Plan) }); err != nil {
				return err
			}
		}
		return session.store.confirmReferences(clean, check)
	})
}

func recoverPortableImport(ctx context.Context, store versionStorage, engine *baseline.Engine, catalog baseline.Catalog) error {
	if catalog.Pending == nil || catalog.Pending.Plan.Action != baseline.Import || catalog.Draft != nil || catalog.IsLegacy() {
		return baseline.ErrPending
	}
	return engine.Abort(*catalog.Pending, func(saved baseline.Catalog, transaction baseline.Transaction) error {
		if saved.Revision != catalog.Revision || transaction != *catalog.Pending {
			return baseline.ErrStale
		}
		check := newVersionPreflight()
		base, ok := saved.SlotVersion(baseline.V0)
		if !ok {
			return baseline.ErrInvalid
		}
		if err := store.host.inspectESP(ctx, store.state); err != nil {
			return err
		}
		for _, version := range saved.Versions {
			if err := store.observe(ctx, check, version.ID.ImageName(), version.Image.FileID); err != nil {
				return err
			}
			if err := store.observe(ctx, check, version.ID.TemplateName(), version.Template.FileID); err != nil {
				return err
			}
		}
		var workingPath []baseline.Version
		if active := saved.Active; active != nil {
			if err := store.observe(ctx, check, activeName, active.FileID); err != nil {
				return err
			}
			var err error
			workingPath, err = versionAncestry(saved, active.Parent)
			if err != nil {
				return err
			}
			for _, version := range workingPath {
				if err := store.observe(ctx, check, version.ID.ImageName(), version.Image.FileID); err != nil {
					return err
				}
			}
		}
		if err := store.mount(ctx, false, false, func(mount versionMount) error {
			for _, version := range saved.Versions {
				path := []baseline.Version{base}
				if version.ID != 0 {
					path = append(path, version)
				}
				if err := store.checkChain(ctx, mount, check, path, version.ID.TemplateName(), version.ID.TemplateName(), false, false, false); err != nil {
					return err
				}
			}
			if saved.Active == nil {
				return absentVersionFile(mount.boot, activeName)
			}
			return store.checkChain(ctx, mount, check, workingPath, activeName, activeName, false, false, false)
		}); err != nil {
			return err
		}
		return store.confirmReferences(ctx, check)
	})
}
