package factorynative

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"syscall"

	"clouddesktop/cloudos/core/internal/baseline"
)

type versionPreflight struct {
	refs map[string]ntfsReference
	seen map[string]os.FileInfo
}

func newVersionPreflight() versionPreflight {
	return versionPreflight{map[string]ntfsReference{}, map[string]os.FileInfo{}}
}

func (check versionPreflight) open(mount versionMount, name string) (versionObject, error) {
	object, err := mount.open(name)
	if err != nil {
		return object, err
	}
	if ref, found := check.refs[name]; found && ref.Number != object.info.Sys().(*syscall.Stat_t).Ino {
		return versionObject{}, errors.Join(fmt.Errorf("%s mounted file differs from its offline NTFS reference", name), object.file.Close())
	}
	if before, found := check.seen[name]; found && !sameNTFSSnapshot(before, object.info) {
		return versionObject{}, errors.Join(fmt.Errorf("%s changed between isolated mounts", name), object.file.Close())
	}
	check.seen[name] = object.info
	return object, nil
}

func (store versionStorage) observe(ctx context.Context, check versionPreflight, name, id string) error {
	if ref, found := check.refs[name]; found && (id == "" || versionFileID(ref) == id) {
		return nil
	}
	ref, err := readVersionReference(ctx, store.state.disk.parts[3], name)
	if err != nil || id != "" && versionFileID(ref) != id {
		return fmt.Errorf("%s does not match its registered NTFS file identity: %v", name, err)
	}
	check.refs[name] = ref
	return nil
}

func versionAncestry(catalog baseline.Catalog, top baseline.VersionID) ([]baseline.Version, error) {
	var path []baseline.Version
	for {
		version, ok := catalog.Lookup(top)
		if !ok || len(path) >= maxVersionChainLayers {
			return nil, errors.New("selected baseline generation is missing or exceeds the supported VHDX chain depth")
		}
		path = append(path, version)
		if top == 0 {
			break
		}
		if version.Parent >= top {
			return nil, errors.New("baseline ancestry is not acyclic")
		}
		top = version.Parent
	}
	slices.Reverse(path)
	return path, nil
}

func mountedVersionArtifact(mount versionMount, object versionObject, fingerprint, full [32]byte, protect bool) (mountedArtifact, error) {
	proof, err := versionFileEvidence(mount.point, object.name, protect)
	if err != nil || proof.File.Reference != object.info.Sys().(*syscall.Stat_t).Ino || proof.File.Size != object.info.Size() || proof.File.Modified != object.info.ModTime().UnixNano() ||
		!protect && proof.File.Changed != object.info.Sys().(*syscall.Stat_t).Ctim.Nano() {
		return mountedArtifact{}, fmt.Errorf("%s immutable Windows protection or file evidence is unconfirmed: %v", object.name, err)
	}
	return mountedArtifact{proof.File, fingerprint, full}, nil
}

func (store versionStorage) checkWindows(ctx context.Context, image *diskImage, full bool, pendingOnly bool) error {
	part, err := certifyVersionVolume(image, store.seal.Inner)
	if err != nil {
		return err
	}
	budget := uint64(quickLogBytes)
	var reader io.ReaderAt = image
	var quick *boundedReaderAt
	if full {
		budget = logMaxBytes
	} else {
		quick = &boundedReaderAt{ctx: ctx, reader: image, remaining: quickActiveBytes}
		reader = quick
	}
	section := io.NewSectionReader(reader, int64(part.first*image.sector), int64(part.count*image.sector))
	err = withReadOnlyNBD(ctx, section, image.sector, func(device string) error {
		if pendingOnly {
			return checkVersionWindowsPending(ctx, device)
		}
		_, err := checkNTFSDevice(ctx, store.host.registered, device, ntfsIdentity{label: "Windows"}, budget)
		return err
	})
	if quick != nil && quick.exhausted.Load() {
		err = errors.Join(err, maintenanceError(errors.New("effective Windows read exceeded the quick-check budget")))
	}
	return errors.Join(err, image.versionReadBudgetError())
}

func (store versionStorage) checkChain(ctx context.Context, mount versionMount, check versionPreflight, path []baseline.Version, leafName, label string, checkInner, full, publication bool) (resultErr error) {
	var versions []versionObject
	var sources []versionSource
	defer func() {
		for _, object := range versions {
			resultErr = errors.Join(resultErr, object.stable(mount), object.file.Close())
		}
	}()
	for _, version := range path {
		name := version.ID.ImageName()
		object, err := check.open(mount, name)
		if err != nil {
			return err
		}
		versions = append(versions, object)
		sources = append(sources, object.source(name))
	}
	leaf, err := check.open(mount, leafName)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, leaf.stable(mount), leaf.file.Close()) }()
	_, effective, fingerprints, err := readVersionChain(ctx, sources, nil, leaf.source(label))
	if err != nil {
		return err
	}
	for index, version := range path {
		object := versions[index]
		proof, err := mountedVersionArtifact(mount, object, fingerprints[index], version.Image.ContentDigest, false)
		if err != nil {
			return fmt.Errorf("%s: %w", object.name, err)
		}
		if observed := proof.bind(check.refs[object.name]); observed != version.Image {
			if observed.FileID != version.Image.FileID || proof.proof.Protection != store.seal.Images[0].File.Protection {
				return fmt.Errorf("%s differs from authenticated immutable image evidence", object.name)
			}
			if err := store.verified.verify(object.name, version.Image, observed, func() error {
				if err := verifyDigest(ctx, object.file, object.info.Size(), version.Image.ContentDigest); err != nil {
					return err
				}
				return object.stable(mount)
			}); err != nil {
				return fmt.Errorf("%s full verification after metadata change: %w", object.name, err)
			}
		}
	}
	if top := path[len(path)-1]; leafName == top.ID.TemplateName() {
		proof, err := mountedVersionArtifact(mount, leaf, [32]byte{}, top.Template.ContentDigest, false)
		if err != nil {
			return fmt.Errorf("%s differs from authenticated compact template evidence: %v", leafName, err)
		}
		if observed := proof.bind(check.refs[leafName]); observed != top.Template {
			ref := check.refs[leafName]
			actual := proof.proof
			actual.Sequence = ref.Sequence
			sealedBlankMatch := top.ID == 0 && store.seal.Images[1].SHA256 == top.Template.ContentDigest && store.seal.Images[1].matchFile(actual) == nil
			ctimeOnlyMatch := observed.FileID == top.Template.FileID && (proof.proof.Protection == store.seal.Images[0].File.Protection || proof.proof.Protection == store.seal.Images[1].File.Protection)
			if !sealedBlankMatch && !ctimeOnlyMatch {
				return fmt.Errorf("%s differs from authenticated compact template evidence: %v", leafName, err)
			}
		}
		if err := verifyDigest(ctx, leaf.file, leaf.info.Size(), top.Template.ContentDigest); err != nil {
			return fmt.Errorf("%s template content changed: %w", leafName, err)
		}
	}
	if checkInner {
		if err := store.checkWindows(ctx, effective, full, false); err != nil {
			return err
		}
		if publication {
			_, effective, _, err := readVersionChain(ctx, sources, nil, leaf.source(label))
			if err != nil {
				return err
			}
			return store.checkWindows(ctx, effective, true, true)
		}
	}
	return nil
}

func (store versionStorage) checkChainOrDisposableNormal(ctx context.Context, mount versionMount, check versionPreflight, path []baseline.Version, leafName, label string, checkInner, full, publication bool) error {
	leaf, err := check.open(mount, leafName)
	if err != nil {
		return err
	}
	leafInfo, envErr := readEnvelope(leaf.file, leaf.info.Size())
	closeErr := errors.Join(leaf.stable(mount), leaf.file.Close())
	if envErr != nil || closeErr != nil {
		return fmt.Errorf("%s: %w", leafName, errors.Join(envErr, closeErr))
	}
	delete(check.seen, leafName)
	if !leafInfo.HasPendingLog() {
		return store.checkChain(ctx, mount, check, path, leafName, label, checkInner, full, publication)
	}
	top := path[len(path)-1]
	if err := store.checkChain(ctx, mount, check, path, top.ID.TemplateName(), top.ID.TemplateName(), false, false, false); err != nil {
		return err
	}
	parentObj, err := check.open(mount, top.ID.ImageName())
	if err != nil {
		return err
	}
	parentInfo, pErr := readEnvelope(parentObj.file, parentObj.info.Size())
	if err := errors.Join(pErr, parentObj.stable(mount), parentObj.file.Close()); err != nil {
		return fmt.Errorf("%s: %w", top.ID.ImageName(), err)
	}
	if err := checkDisposableNormalLineage(top.ID.ImageName(), parentInfo, leafInfo); err != nil {
		return fmt.Errorf("%s: %w", leafName, err)
	}
	return nil
}

func (store versionStorage) initialize(ctx context.Context, persist func(base, blank baseline.Artifact, legacy string) error) error {
	return store.initializeCatalog(ctx, false, persist)
}

func (store versionStorage) initializeCatalog(ctx context.Context, fromFreshSeal bool, persist func(base, blank baseline.Artifact, legacy string) error) error {
	check := newVersionPreflight()
	for _, name := range imageNames {
		if err := store.observe(ctx, check, name, ""); err != nil {
			return err
		}
	}
	var baseArt, blankArt baseline.Artifact
	err := store.mount(ctx, false, true, func(mount versionMount) (resultErr error) {
		var objects [3]versionObject
		var sources [3]chainSource
		for index, name := range imageNames {
			object, err := check.open(mount, name)
			if err != nil {
				return err
			}
			defer func() { resultErr = errors.Join(resultErr, object.stable(mount), object.file.Close()) }()
			objects[index] = object
			sources[index] = object.source(name).Source
		}
		if !fromFreshSeal {
			if err := authenticateBaseline(ctx, store.host.registered, sources); err != nil {
				return err
			}
		}
		base := []versionSource{objects[0].source(baseName)}
		_, active, fingerprints, err := readVersionChain(ctx, base, nil, objects[1].source(activeName))
		if err != nil {
			return err
		}
		if err := store.checkWindows(ctx, active, true, false); err != nil {
			return err
		}
		if _, _, _, err := readVersionChain(ctx, base, fingerprints, objects[2].source(blankName)); err != nil {
			return err
		}
		for index, slot := range []*baseline.Artifact{&baseArt, &blankArt} {
			object := objects[index*2]
			sealed := store.seal.Images[index]
			var metadata [32]byte
			if index == 0 {
				metadata = fingerprints[0]
			}
			proof, err := mountedVersionArtifact(mount, object, metadata, sealed.SHA256, false)
			if err != nil {
				return err
			}
			ref := check.refs[object.name]
			actual := proof.proof
			actual.Sequence = ref.Sequence
			if err := sealed.matchFile(actual); err != nil {
				return err
			}
			*slot = proof.bind(ref)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := store.confirmReferences(ctx, check); err != nil {
		return err
	}
	if err := store.host.recheck(ctx, store.state); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return persist(baseArt, blankArt, versionFileID(check.refs[activeName]))
}

func (store versionStorage) confirmReferences(ctx context.Context, check versionPreflight) error {
	for name, before := range check.refs {
		after, err := store.reference(ctx, name, before.Number)
		if err != nil || after != before {
			return fmt.Errorf("%s changed identity across unmount: %v", name, err)
		}
	}
	return nil
}

func (store versionStorage) apply(ctx context.Context, engine *baseline.Engine, catalog baseline.Catalog, action baseline.Action) error {
	plan, err := engine.Plan(action)
	if err != nil {
		return err
	}
	check := newVersionPreflight()
	top := plan.Parent
	switch action {
	case baseline.RollbackPrevious:
		top = plan.Version
	case baseline.Publish, baseline.PublishPersistent:
		top = plan.Source
	}
	path, err := versionAncestry(catalog, top)
	if err != nil {
		return err
	}
	observePath := func(path []baseline.Version) error {
		for _, version := range path {
			if err := store.observe(ctx, check, version.ID.ImageName(), version.Image.FileID); err != nil {
				return err
			}
		}
		return nil
	}
	if err := observePath(path); err != nil {
		return err
	}
	template := path[len(path)-1]
	if err := store.observe(ctx, check, template.ID.TemplateName(), template.Template.FileID); err != nil {
		return err
	}
	type workingCheck struct {
		name       string
		label      string
		path       []baseline.Version
		disposable bool
	}
	var working []workingCheck
	observeWorking := func(name, label, fileID string, parent baseline.VersionID, disposable bool) error {
		workPath, err := versionAncestry(catalog, parent)
		if err != nil {
			return err
		}
		if err := observePath(workPath); err != nil {
			return err
		}
		if disposable {
			workTop := workPath[len(workPath)-1]
			if err := store.observe(ctx, check, workTop.ID.TemplateName(), workTop.Template.FileID); err != nil {
				return err
			}
		}
		if err := store.observe(ctx, check, name, fileID); err != nil {
			return err
		}
		working = append(working, workingCheck{name, label, workPath, disposable})
		return nil
	}
	if active := catalog.Active; active != nil {
		disposable := active.Role == baseline.NormalRole && catalog.DraftPath() != activeName && (action == baseline.Normal || action == baseline.StartPersistent || action == baseline.StartUpdate || action == baseline.Discard || action == baseline.RollbackPrevious)
		if err := observeWorking(activeName, activeName, active.FileID, active.Parent, disposable); err != nil {
			return err
		}
	}
	if name := catalog.DraftPath(); name != "" && name != activeName {
		if err := observeWorking(name, name, catalog.Draft.FileID, catalog.Draft.Parent, false); err != nil {
			return err
		}
	}
	full := action.Publishes()
	checkMounted := func(mount versionMount) error {
		if catalog.Active == nil {
			if err := absentVersionFile(mount.boot, activeName); err != nil {
				return fmt.Errorf("unregistered or unverifiable active.vhdx; refusing to overwrite it: %w", err)
			}
		}
		if action.Boots() {
			parent, err := check.open(mount, top.ImageName())
			if err != nil {
				return err
			}
			info, err := readEnvelope(parent.file, parent.info.Size())
			if err := errors.Join(err, parent.file.Close()); err != nil {
				return err
			}
			if err := mount.checkSpace(info.VirtualDiskSize); err != nil {
				return err
			}
		}
		if full {
			if err := errors.Join(absentVersionFile(mount.boot, plan.Version.ImageName()), absentVersionFile(mount.boot, plan.Version.TemplateName())); err != nil {
				return err
			}
		}
		for _, file := range working {
			publication := full && (file.name == catalog.DraftPath() || catalog.Persistent() && file.name == activeName)
			if file.disposable && !publication {
				if err := store.checkChainOrDisposableNormal(ctx, mount, check, file.path, file.name, file.label, true, false, false); err != nil {
					return err
				}
				continue
			}
			if err := store.checkChain(ctx, mount, check, file.path, file.name, file.label, true, publication, publication); err != nil {
				return err
			}
		}
		return store.checkChain(ctx, mount, check, path, template.ID.TemplateName(), template.ID.TemplateName(), true, full, false)
	}
	if err := store.mount(ctx, false, full, checkMounted); err != nil {
		return err
	}
	if err := store.confirmReferences(ctx, check); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	transaction, err := engine.Prepare(action)
	if err != nil {
		return err
	}
	if transaction.Plan != plan {
		return errors.New("durable intent differs from verified plan")
	}
	evidence, err := store.transact(ctx, catalog, transaction, path, check)
	if err != nil {
		return errors.Join(baseline.ErrPending, err)
	}
	if err := store.host.recheck(ctx, store.state); err != nil {
		return errors.Join(baseline.ErrPending, err)
	}
	if err := ctx.Err(); err != nil {
		return errors.Join(baseline.ErrPending, err)
	}
	return engine.Commit(transaction, evidence)
}
