package factorynative

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"time"

	"clouddesktop/cloudos/core/internal/systemcatalog"
)

type FastbootCheck struct {
	InstanceID     string `json:"instanceId"`
	Slot           string `json:"slot"`
	V1Revision     uint64 `json:"v1Revision"`
	FreeBytes      uint64 `json:"freeBytes"`
	VirtualBytes   uint64 `json:"virtualBytes"`
	RequiredBytes  uint64 `json:"requiredBytes"`
	ShortfallBytes uint64 `json:"shortfallBytes"`
	VerifiedBytes  uint64 `json:"verifiedBytes"`
	HashMillis     int64  `json:"hashMillis"`
}

func checkFastbootPool(ctx context.Context, catalog systemcatalog.Catalog, id string, free uint64, verify windowsDeploymentCheck) (FastbootCheck, error) {
	report := FastbootCheck{InstanceID: id, FreeBytes: free}
	if pending, err := readPendingWindowsBoot(catalog.Dir); err != nil || pending != nil {
		return report, errors.Join(systemcatalog.ErrBusy, err)
	}
	err := catalog.WithBootFiles(id, func(pool string, instance systemcatalog.Instance, files map[systemcatalog.Role]*os.File) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !instance.BootDeploymentReserved || instance.OSType != "windows" || instance.InstanceID != id {
			return systemcatalog.ErrOwnership
		}
		if instance.WindowsMode() != "restore" {
			return errors.New("不还原实例不能使用还原预备启动")
		}
		entry, err := verify(pool, instance, files)
		if err != nil {
			return err
		}
		if !windowsBootEntry.MatchString(entry) {
			return errInstanceBootEntryMissing
		}
		active := files[systemcatalog.RoleActive]
		if err := requireEmptyWindowsLeaf(active); err != nil {
			return err
		}
		report.Slot, report.V1Revision = instance.DefaultSlot, instance.V1Revision
		virtual, budget, err := bootSpace(active, free)
		report.VirtualBytes = virtual
		report.RequiredBytes, report.ShortfallBytes = budget.Required, budget.Shortfall
		if err != nil {
			return err
		}
		started := time.Now()
		defer func() { report.HashMillis = time.Since(started).Milliseconds() }()
		for _, artifact := range instance.Artifacts {
			file := files[artifact.Role]
			digest, err := hex.DecodeString(artifact.SHA256)
			if file == nil || err != nil || len(digest) != 32 {
				return systemcatalog.ErrOwnership
			}
			if err := verifyDigest(ctx, file, artifact.Bytes, [32]byte(digest)); err != nil {
				return fmt.Errorf("%s: %w", artifact.Role, err)
			}
			current, err := file.Stat()
			if err != nil || current.Size() != artifact.Bytes || !current.ModTime().Equal(artifact.Modified) {
				return errors.Join(systemcatalog.ErrOwnership, err)
			}
			report.VerifiedBytes += uint64(artifact.Bytes)
		}
		return ctx.Err()
	})
	return report, err
}
