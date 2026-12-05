package factorynative

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"

	"clouddesktop/guestool/internal/imagebundle"
)

func (blank blankDistributionTarget) verifyCandidates(ctx context.Context, manifest imagebundle.Manifest) error {
	return blank.mount(ctx, false, func(point string) error {
		return withDistributionScratch(point, manifest, false, func(scratch *os.Root, path string) error {
			var sources []versionSource
			var candidates []*os.File
			defer func() {
				for _, file := range candidates {
					_ = file.Close()
				}
			}()
			for _, candidate := range []struct {
				member *imagebundle.Member
				name   string
			}{{&manifest.V0, imagebundle.V0Filename}, {manifest.V1, imagebundle.V1Filename}} {
				if candidate.member == nil {
					continue
				}
				if err := noAlternateType(path, candidate.name, false); err != nil {
					return err
				}
				file, info, err := openRegular(scratch, candidate.name, imagebundle.MaxMemberSize)
				if err != nil {
					return err
				}
				candidates = append(candidates, file)
				err = matchDistributionMember(file, info, *candidate.member)
				if err := errors.Join(err, requireSnapshot(scratch, candidate.name, info)); err != nil {
					return err
				}
				sources = append(sources, versionSource{candidate.name, chainSource{file, info.Size()}})
			}
			if len(sources) == 2 {
				_, effective, _, err := readVersionChain(ctx, sources[:1], nil, sources[1])
				if err != nil {
					return err
				}
				if _, _, err := windowsVolume(effective); err != nil {
					return err
				}
			} else {
				base := sources[0].Source
				info, err := readEnvelope(base.Reader, base.Size)
				if err != nil {
					return err
				}
				disk, err := loadDiskImage(base.Reader, info, nil, false)
				if err != nil {
					return err
				}
				if _, _, err := windowsVolume(disk); err != nil {
					return err
				}
			}
			return (versionMount{point: point}).checkSpace(uint64(manifest.V0.VirtualSize))
		})
	})
}

func (blank blankDistributionTarget) installBase(ctx context.Context, manifest imagebundle.Manifest, registered *profile) error {
	return blank.mount(ctx, true, func(point string) (result error) {
		root, err := os.OpenRoot(point)
		if err != nil {
			return err
		}
		defer func() { result = errors.Join(result, root.Close()) }()
		if err := root.Mkdir("CloudOS", 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		cloud, err := factoryDir(root, "CloudOS")
		if err != nil {
			return err
		}
		defer func() { result = errors.Join(result, cloud.Close()) }()
		if err := cloud.Mkdir("Boot", 0700); err != nil {
			return err
		}
		boot, err := factoryDir(cloud, "Boot")
		if err != nil {
			return err
		}
		defer func() { result = errors.Join(result, boot.Close()) }()
		mount := versionMount{point, boot}
		if err := promoteDistributionCandidate(ctx, point, manifest, manifest.V0, baseName); err != nil {
			return err
		}
		base, err := mount.open(baseName)
		if err != nil {
			return err
		}
		defer func() { result = errors.Join(result, base.file.Close()) }()
		if err := mount.create(blankName, base, false); err != nil {
			return err
		}
		if err := mount.create(activeName, base, false); err != nil {
			return err
		}
		template, err := mount.open(blankName)
		if err != nil {
			return err
		}
		defer func() { result = errors.Join(result, template.file.Close()) }()
		if registered.blank, err = versionFileDigest(ctx, template); err != nil {
			return err
		}
		for _, path := range []string{point, filepath.Join(point, "CloudOS"), filepath.Join(point, "CloudOS", "Boot"),
			filepath.Join(point, "CloudOS", "Boot", baseName), filepath.Join(point, "CloudOS", "Boot", blankName)} {
			if err := protectFirstInstall(path); err != nil {
				return err
			}
		}
		return errors.Join(syncFactoryDir(boot), syncFactoryDir(cloud), syncFactoryDir(root))
	})
}

func firstInstallDescriptor() []byte {
	system := []byte{1, 1, 0, 0, 0, 0, 0, 5, 18, 0, 0, 0}
	admins := []byte{1, 2, 0, 0, 0, 0, 0, 5, 32, 0, 0, 0, 32, 2, 0, 0}
	everyone := []byte{1, 1, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0}
	acl := []byte{2, 0, 0, 0, 3, 0, 0, 0}
	for _, ace := range []struct {
		sid    []byte
		rights uint32
	}{{system, 0x001f01ff}, {admins, 0x001f01ff}, {everyone, 0x001200a9}} {
		acl = le.AppendUint32(append(acl, 0, 0, byte(8+len(ace.sid)), 0), ace.rights)
		acl = append(acl, ace.sid...)
	}
	le.PutUint16(acl[2:], uint16(len(acl)))
	sd := []byte{1, 0, 4, 0x90}
	sd = le.AppendUint32(sd, 20)
	sd = le.AppendUint32(sd, 32)
	sd = le.AppendUint32(sd, 0)
	sd = le.AppendUint32(sd, 48)
	sd = append(append(sd, system...), admins...)
	return append(sd, acl...)
}

func protectFirstInstall(path string) error {
	descriptor := firstInstallDescriptor()
	if err := checkWindowsReadOnly(descriptor); err != nil {
		return err
	}
	if err := syscall.Setxattr(path, "system.ntfs_acl", descriptor, 0); err != nil {
		return err
	}
	actual, err := versionDescriptor(path)
	if err != nil || !bytes.Equal(actual, descriptor) {
		return errors.Join(errors.New("first-install immutable Windows ACL did not read back verbatim"), err)
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(file.Sync(), file.Close())
}
