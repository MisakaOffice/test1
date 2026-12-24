package factorynative

import (
	"context"
	"errors"
	"fmt"
	"os"
	"syscall"

	"clouddesktop/cloudos/core/internal/baseline"
)

type versionWriteback struct {
	name   string
	number uint64
	before ntfsReference
	set    func(ntfsReference)
}

func (store versionStorage) transact(ctx context.Context, catalog baseline.Catalog, transaction baseline.Transaction, path []baseline.Version, check versionPreflight) (baseline.Evidence, error) {
	var evidence baseline.Evidence
	action := transaction.Plan.Action
	if action == baseline.RollbackPrevious {
		return evidence, nil
	}
	var readback []versionWriteback
	changed := map[string]bool{}
	missing := map[string]bool{}
	newRefs := map[string]ntfsReference{}
	draftPath := catalog.DraftPath()
	full := action.Publishes()
	err := store.mount(ctx, true, full, func(mount versionMount) (resultErr error) {
		observe := func(name string, was ntfsReference, bind func(ntfsReference)) error {
			object, err := mount.open(name)
			if err != nil {
				return err
			}
			defer object.file.Close()
			number := object.info.Sys().(*syscall.Stat_t).Ino
			if was.Number != 0 && number != was.Number {
				return fmt.Errorf("%s is not the same NTFS file after switch", name)
			}
			readback = append(readback, versionWriteback{name, number, was, bind})
			return object.stable(mount)
		}
		move := func(old, next string) error {
			object, err := check.open(mount, old)
			if err != nil {
				return err
			}
			defer object.file.Close()
			if err := moveVersionFile(mount.boot, old, next, object.info); err != nil {
				return err
			}
			changed[old], missing[old] = true, true
			delete(missing, next)
			return nil
		}
		setActive := func(ref ntfsReference) { evidence.ActiveFileID = versionFileID(ref) }
		setRetired := func(ref ntfsReference) { evidence.RetiredFileID = versionFileID(ref) }
		setParked := func(ref ntfsReference) { evidence.ParkedDraftFileID = versionFileID(ref) }
		retire := func(name string) error {
			if err := move(name, transaction.RetiredName()); err != nil {
				return err
			}
			return observe(transaction.RetiredName(), check.refs[name], setRetired)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if catalog.Active == nil {
			if err := absentVersionFile(mount.boot, activeName); err != nil {
				return err
			}
		}
		if full {
			imageName := transaction.Plan.Version.ImageName()
			templateName := transaction.Plan.Version.TemplateName()
			if err := errors.Join(absentVersionFile(mount.boot, imageName), absentVersionFile(mount.boot, templateName)); err != nil {
				return err
			}
			source := draftPath
			if action == baseline.PublishPersistent {
				source = activeName
			}
			if err := composeMountedVersion(ctx, mount, check, path, source, imageName); err != nil {
				return err
			}
			image, template, err := store.freeze(ctx, mount, check, path[:1], imageName, templateName)
			if err != nil {
				return err
			}
			if err := observe(imageName, ntfsReference{Number: image.proof.Reference}, func(ref ntfsReference) { evidence.Image = image.bind(ref) }); err != nil {
				return err
			}
			if err := observe(templateName, ntfsReference{Number: template.proof.Reference}, func(ref ntfsReference) { evidence.Template = template.bind(ref) }); err != nil {
				return err
			}
			if action == baseline.PublishPersistent {
				return retire(activeName)
			}
			evidence.DraftFileID = catalog.Draft.FileID
			if draftPath == activeName {
				return retire(activeName)
			}
			if catalog.Active != nil {
				return observe(activeName, check.refs[activeName], setActive)
			}
			return nil
		}
		if action == baseline.DiscardPersistent {
			return retire(activeName)
		}
		if action == baseline.ResumePersistent {
			return observe(activeName, check.refs[activeName], setActive)
		}
		if action == baseline.Discard {
			if err := retire(draftPath); err != nil {
				return err
			}
			if draftPath != activeName && catalog.Active != nil {
				return observe(activeName, check.refs[activeName], setActive)
			}
			return nil
		}
		parent := path[len(path)-1].ID
		parentFile, err := check.open(mount, parent.ImageName())
		if err != nil {
			return err
		}
		defer func() { resultErr = errors.Join(resultErr, parentFile.stable(mount), parentFile.file.Close()) }()
		if action == baseline.Resume {
			info, err := readEnvelope(parentFile.file, parentFile.info.Size())
			if err != nil {
				return err
			}
			if err := mount.checkSpace(info.VirtualDiskSize); err != nil {
				return err
			}
			if draftPath != activeName {
				if catalog.Active != nil {
					if err := retire(activeName); err != nil {
						return err
					}
				}
				if err := move(draftPath, activeName); err != nil {
					return err
				}
			}
			return observe(activeName, check.refs[draftPath], setActive)
		}
		stage := transaction.StageName()
		top := path[len(path)-1]
		info, err := readEnvelope(parentFile.file, parentFile.info.Size())
		if err != nil {
			return err
		}
		if err := mount.checkSpace(info.VirtualDiskSize); err != nil {
			return err
		}
		template, err := check.open(mount, parent.TemplateName())
		if err != nil {
			return err
		}
		defer func() { resultErr = errors.Join(resultErr, template.stable(mount), template.file.Close()) }()
		if err := absentVersionFile(mount.boot, stage); err != nil {
			return err
		}
		if err := stageVersionTemplate(ctx, mount.boot, stage, template.file, template.info.Size(), top.Template.ContentDigest); err != nil {
			return err
		}
		if err := store.checkChain(ctx, mount, check, path, stage, parent.TemplateName(), false, false, false); err != nil {
			return err
		}
		if catalog.Active != nil {
			if draftPath == activeName {
				if err := move(activeName, catalog.Draft.Name()); err != nil {
					return err
				}
				if err := observe(catalog.Draft.Name(), check.refs[activeName], setParked); err != nil {
					return err
				}
			} else if err := retire(activeName); err != nil {
				return err
			}
		}
		if draftPath != "" && draftPath != activeName {
			if err := observe(draftPath, check.refs[draftPath], setParked); err != nil {
				return err
			}
		}
		if err := move(stage, activeName); err != nil {
			return err
		}
		return observe(activeName, ntfsReference{}, setActive)
	})
	if err != nil {
		return evidence, err
	}
	for _, item := range readback {
		ref, err := store.reference(ctx, item.name, item.number)
		if err != nil || item.before.Sequence != 0 && ref != item.before {
			return evidence, fmt.Errorf("post-switch NTFS identity for %s differs: %v", item.name, err)
		}
		item.set(ref)
		newRefs[item.name] = ref
	}
	for name, before := range check.refs {
		if !changed[name] {
			ref, err := store.reference(ctx, name, before.Number)
			if err != nil || ref != before {
				return evidence, fmt.Errorf("untouched NTFS file %s changed: %v", name, err)
			}
		}
	}
	boots := action.Boots()
	if len(missing) != 0 || full || boots {
		err := store.mount(ctx, false, full, func(mount versionMount) error {
			for name := range missing {
				if err := absentVersionFile(mount.boot, name); err != nil {
					return err
				}
			}
			if full {
				newVersion := baseline.Version{ID: transaction.Plan.Version, Parent: transaction.Plan.Parent, Image: evidence.Image, Template: evidence.Template}
				for _, name := range []string{newVersion.ID.ImageName(), newVersion.ID.TemplateName()} {
					check.refs[name] = newRefs[name]
				}
				if err := store.checkChain(ctx, mount, check, []baseline.Version{path[0], newVersion}, newVersion.ID.TemplateName(), newVersion.ID.TemplateName(), true, true, false); err != nil {
					return err
				}
				return confirmVersionContent(ctx, mount, check, newVersion)
			}
			if boots {
				delete(check.seen, activeName)
				check.refs[activeName] = newRefs[activeName]
				label := activeName
				if action != baseline.Resume && action != baseline.ResumePersistent {
					label = path[len(path)-1].ID.TemplateName()
				}
				return store.checkChain(ctx, mount, check, path, activeName, label, false, false, false)
			}
			return nil
		})
		if err != nil {
			return evidence, err
		}
	}
	return evidence, nil
}

func composeMountedVersion(ctx context.Context, mount versionMount, check versionPreflight, path []baseline.Version, leafName, imageName string) (resultErr error) {
	sources := make([]versionSource, 0, len(path))
	for _, version := range path {
		object, err := check.open(mount, version.ID.ImageName())
		if err != nil {
			return err
		}
		defer func() { resultErr = errors.Join(resultErr, object.stable(mount), object.file.Close()) }()
		sources = append(sources, object.source(object.name))
	}
	leaf, err := check.open(mount, leafName)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, leaf.stable(mount), leaf.file.Close()) }()
	info, err := readEnvelope(sources[0].Source.Reader, sources[0].Source.Size)
	if err != nil {
		return err
	}
	_, err = composeVersion(ctx, mount.boot, imageName, sources, leaf.source(leafName), func(required uint64) error {
		return mount.checkSpace(info.VirtualDiskSize + required)
	})
	return err
}

func (store versionStorage) freeze(ctx context.Context, mount versionMount, check versionPreflight, path []baseline.Version, imageName, templateName string) (_ mountedArtifact, _ mountedArtifact, resultErr error) {
	image, err := mount.open(imageName)
	if err != nil {
		return mountedArtifact{}, mountedArtifact{}, err
	}
	defer func() { resultErr = errors.Join(resultErr, image.file.Close()) }()
	info, err := readEnvelope(image.file, image.info.Size())
	if err != nil {
		return mountedArtifact{}, mountedArtifact{}, err
	}
	if err := mount.checkSpace(info.VirtualDiskSize); err != nil {
		return mountedArtifact{}, mountedArtifact{}, err
	}
	full, err := versionFileDigest(ctx, image)
	if err != nil {
		return mountedArtifact{}, mountedArtifact{}, err
	}
	imageProof, err := mountedVersionArtifact(mount, image, [32]byte{}, full, true)
	if err != nil {
		return mountedArtifact{}, mountedArtifact{}, err
	}
	if err := mount.create(templateName, image, false); err != nil {
		return mountedArtifact{}, mountedArtifact{}, err
	}
	template, err := mount.open(templateName)
	if err != nil {
		return mountedArtifact{}, mountedArtifact{}, err
	}
	defer func() { resultErr = errors.Join(resultErr, template.file.Close()) }()
	fullTemplate, err := versionFileDigest(ctx, template)
	if err != nil {
		return mountedArtifact{}, mountedArtifact{}, err
	}
	templateProof, err := mountedVersionArtifact(mount, template, [32]byte{}, fullTemplate, true)
	if err != nil {
		return mountedArtifact{}, mountedArtifact{}, err
	}
	sources := make([]versionSource, 0, len(path)+1)
	for _, version := range path {
		object, err := check.open(mount, version.ID.ImageName())
		if err != nil {
			return mountedArtifact{}, mountedArtifact{}, err
		}
		defer func() { resultErr = errors.Join(resultErr, object.stable(mount), object.file.Close()) }()
		sources = append(sources, object.source(object.name))
	}
	sources = append(sources, image.source(imageName))
	_, _, fingerprints, err := readVersionChain(ctx, sources, nil, template.source(templateName))
	if err != nil {
		return mountedArtifact{}, mountedArtifact{}, err
	}
	imageProof.meta = fingerprints[len(fingerprints)-1]
	if err := errors.Join(imageProof.stable(mount, image), templateProof.stable(mount, template)); err != nil {
		return mountedArtifact{}, mountedArtifact{}, err
	}
	return imageProof, templateProof, errors.Join(syncFactoryDir(mount.boot), ctx.Err())
}

func (proof mountedArtifact) stable(mount versionMount, before versionObject) error {
	after, err := mount.boot.Lstat(before.name)
	if err != nil || !after.Mode().IsRegular() || !os.SameFile(before.info, after) || after.Size() != proof.proof.Size || after.ModTime().UnixNano() != proof.proof.Modified {
		return fmt.Errorf("sealed VHDX %s changed before directory sync: %v", before.name, err)
	}
	stat := after.Sys().(*syscall.Stat_t)
	if stat.Nlink != 1 || stat.Ino != proof.proof.Reference || stat.Ctim.Nano() != proof.proof.Changed {
		return fmt.Errorf("sealed VHDX %s changed after ACL readback", before.name)
	}
	return nil
}
