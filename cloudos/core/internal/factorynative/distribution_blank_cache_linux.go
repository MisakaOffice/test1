package factorynative

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"clouddesktop/cloudos/core/internal/cachelayout"
	"clouddesktop/cloudos/core/internal/imagebundle"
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
		cloud, err := distributionChild(root, filepath.Dir(cachelayout.Systems), false, checkDistributionDirectory)
		if err != nil {
			return err
		}
		defer func() { result = errors.Join(result, cloud.Close()) }()
		systems, err := distributionChild(cloud, filepath.Base(cachelayout.Systems), true, checkDistributionDirectory)
		if err != nil {
			return err
		}
		defer func() { result = errors.Join(result, systems.Close()) }()
		if err := systems.Mkdir(cachelayout.FactoryDir, 0700); err != nil {
			return err
		}
		boot, err := factoryDir(systems, cachelayout.FactoryDir)
		if err != nil {
			return err
		}
		defer func() { result = errors.Join(result, boot.Close()) }()
		if err := checkDistributionDirectory(boot, true); err != nil {
			return err
		}
		mount := versionMount{point, boot}
		if err := moveDistributionCandidate(ctx, mount, manifest, manifest.V0, baseName, nil); err != nil {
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
		for _, dir := range []*os.Root{root, cloud} {
			if err := checkDistributionDirectory(dir, true); err != nil {
				return err
			}
		}
		for _, file := range []*os.File{base.file, template.file} {
			if err := protectFirstInstall(fmt.Sprintf("/proc/self/fd/%d", file.Fd())); err != nil {
				return err
			}
		}
		return errors.Join(syncFactoryDir(boot), syncFactoryDir(systems), syncFactoryDir(cloud), syncFactoryDir(root))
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
	return protectDistributionObject(path, firstInstallDescriptor())
}

func distributionDirectoryDescriptor(path string) []byte {
	if filepath.Base(path) == filepath.Base(cachelayout.Systems) {
		return instanceDirectoryDescriptor()
	}
	return firstInstallDescriptor()
}

func protectDistributionObject(path string, descriptor []byte) error {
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
