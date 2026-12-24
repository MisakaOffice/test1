package factorynative

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"

	"clouddesktop/cloudos/core/internal/imagebundle"
	"clouddesktop/cloudos/core/internal/systemcatalog"
	"clouddesktop/cloudos/core/internal/vhdx"
)

type InstancePreparation func(poolID, instanceID, stageDir string) ([]systemcatalog.Artifact, error)

func writeInstanceAssets(ctx context.Context, dir string, manifest imagebundle.Manifest, target InstanceBCDTarget, template []byte) ([]systemcatalog.Artifact, error) {
	data, err := PrepareInstanceBCD(template, target)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	parentName, member := imagebundle.V0Filename, manifest.V0
	if manifest.DefaultSlot == imagebundle.SlotV1 && manifest.V1 != nil {
		parentName, member = imagebundle.V1Filename, *manifest.V1
		if err := vhdx.VerifyChild(filepath.Join(dir, imagebundle.V0Filename), filepath.Join(dir, parentName)); err != nil {
			return nil, fmt.Errorf("实例 V1 的父盘与本地 V0 不匹配: %w", err)
		}
	}
	parent, err := vhdx.Inspect(filepath.Join(dir, parentName))
	if err != nil || parent.HasPendingLog() || parent.DataWriteGUID.String() != member.DataWriteGUID || parent.VirtualDiskID.String() != member.VirtualDiskID || parent.VirtualDiskSize != uint64(member.VirtualSize) {
		return nil, errors.Join(errors.New("实例还原点与导入清单不一致"), err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var artifacts []systemcatalog.Artifact
	expectedBCD := sha256.Sum256(data)
	for _, name := range []string{activeName, "instance.bcd"} {
		file, err := root.OpenFile(name, os.O_RDWR|os.O_EXCL|os.O_CREATE, 0600)
		if err != nil {
			return nil, err
		}
		role := systemcatalog.RoleActive
		if name == activeName {
			opts := vhdx.CreateOptions{VirtualDiskSize: parent.VirtualDiskSize, LogicalSectorSize: parent.LogicalSectorSize, PhysicalSectorSize: parent.PhysicalSectorSize, VirtualDiskID: parent.VirtualDiskID, Parent: &vhdx.ParentSpec{DataWriteGUID: parent.DataWriteGUID, RelativePath: `.\` + parentName}}
			err = vhdx.WriteDifferencing(ctx, file, opts, slices.Values([]uint64{}), func(uint64, []byte) (bool, error) { return false, errors.New("unexpected block in empty child") })
		} else {
			role = systemcatalog.RoleBootConfig
			_, err = file.Write(data)
		}
		digest := sha256.New()
		if err == nil {
			err = file.Sync()
		}
		if err == nil {
			_, err = file.Seek(0, io.SeekStart)
		}
		if err == nil {
			_, err = io.Copy(digest, file)
		}
		if err = errors.Join(err, file.Close()); err != nil {
			return nil, err
		}
		if role == systemcatalog.RoleBootConfig && !bytes.Equal(digest.Sum(nil), expectedBCD[:]) {
			return nil, errors.New("独立 BCD 写入校验失败")
		}
		artifacts = append(artifacts, systemcatalog.Artifact{Role: role, Name: name, SHA256: fmt.Sprintf("%x", digest.Sum(nil))})
	}
	if err := vhdx.VerifyChild(filepath.Join(dir, parentName), filepath.Join(dir, activeName)); err != nil {
		return nil, err
	}
	return artifacts, ctx.Err()
}
