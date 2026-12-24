package factorynative

import (
	"context"
	"errors"
	"fmt"
	"os"

	"clouddesktop/cloudos/core/internal/systemcatalog"
)

func DeployInstanceBoot(ctx context.Context, id string) (InstanceDeployment, error) {
	if standaloneInstancePool() {
		return deployStandaloneInstance(ctx, id)
	}
	var receipt InstanceDeployment
	err := withInstancePoolSession(ctx, false, nil, func(catalog systemcatalog.Catalog, _ InstancePreparation, _ string, session *portableSession) error {
		if session == nil || !session.store.state.disk.installed {
			return errors.New("引导部署需要硬盘安装的 CloudOS 和已登记的 Windows 工厂配置")
		}
		if session.catalog.Draft != nil || session.store.state.next != nil {
			return errors.New("请先处理工厂系统的更新草稿或待启动操作")
		}
		state, registered := session.store.state, session.store.host.registered
		return catalog.WithBootDeployment(id, func(pool string, instance systemcatalog.Instance, files map[systemcatalog.Role]*os.File, protect func() error) error {
			target := InstanceBCDTarget{DiskGUID: registered.disk, ESPPartUUID: registered.esp, CachePartUUID: registered.cache, PoolID: pool, InstanceID: id}
			var bcd []byte
			preflight := func() error {
				if err := verifyInstanceBootFiles(target, instance, files); err != nil {
					return err
				}
				var err error
				bcd, err = fileBound(files[systemcatalog.RoleBootConfig], instanceBCDMax)
				if err != nil {
					return err
				}
				if err := session.store.host.withVerifiedBCD(ctx, state, func(factory []byte) error {
					template, err := selectInstanceBCDTemplate(factory, target, readProvisionedInstanceBCD)
					if err != nil {
						return err
					}
					return VerifyInstanceBCDCopy(template, bcd, target)
				}); err != nil {
					return fmt.Errorf("本机启动模板无法复核已登记的实例配置：%w", err)
				}
				return preflightInstanceEFI(state, target)
			}
			entry, err := installInstanceBoot(ctx, preflight, protect, func() error { return deployInstanceESP(ctx, state, target, instance, bcd) }, func() error { return verifyInstanceESP(ctx, state, target, instance) }, func() (bootEntry, error) { return registerInstanceEFI(ctx, state, target) })
			if err != nil {
				return err
			}
			receipt = InstanceDeployment{SchemaVersion: 1, InstanceID: id, FirmwareEntry: fmt.Sprintf("Boot%04X", entry.num), Status: "registered"}
			return nil
		})
	})
	if err != nil {
		return InstanceDeployment{}, err
	}
	return receipt, nil
}
