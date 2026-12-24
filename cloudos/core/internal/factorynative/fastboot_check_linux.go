package factorynative

import (
	"context"
	"errors"
	"math/bits"
	"os"
	"path/filepath"
	"syscall"

	"clouddesktop/cloudos/core/internal/systemcatalog"
)

func InspectFastboot(ctx context.Context, id string) (FastbootCheck, error) {
	var report FastbootCheck
	if !p3InstanceID.MatchString(id) || standaloneInstancePool() {
		return report, errors.New("需要已登记独立 Windows 引导的安装版 CloudOS")
	}
	err := withInstancePoolSession(ctx, false, nil, func(catalog systemcatalog.Catalog, _ InstancePreparation, _ string, session *portableSession) error {
		if session == nil || !session.store.state.disk.installed || session.catalog.Draft != nil || session.store.state.next != nil {
			return errors.New("需要硬盘安装版，且不能有待处理的启动或更新")
		}
		free, err := fastbootCapacity(catalog.BackingDir)
		if err != nil {
			return err
		}
		report, err = checkFastbootPool(ctx, catalog, id, free, windowsDeploymentVerifier(ctx, session))
		return err
	})
	return report, err
}

func fastbootCapacity(point string) (uint64, error) {
	if _, err := os.Lstat(filepath.Join(efiDirectory, repairIntentName+"-"+repairIntentGUID)); !errors.Is(err, os.ErrNotExist) {
		return 0, errors.New("无法排除待处理的磁盘修复请求")
	}
	var stat syscall.Statfs_t
	if err := syscall.Statfs(point, &stat); err != nil {
		return 0, err
	}
	unit := stat.Frsize
	if unit == 0 {
		unit = stat.Bsize
	}
	high, free := bits.Mul64(stat.Bavail, uint64(unit))
	if high != 0 || unit <= 0 || stat.Blocks == 0 || stat.Bavail > stat.Blocks {
		return 0, errors.New("WINCACHE 容量信息无效")
	}
	return free, nil
}
