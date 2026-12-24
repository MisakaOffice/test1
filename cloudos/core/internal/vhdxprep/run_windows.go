package vhdxprep

import (
	"context"
	"debug/pe"
)

func runPlatform(ctx context.Context, config Config) (Result, error) {
	if config.Operation == ProtectFactory {
		return protectFactoryCache(ctx, config)
	}
	target := &windowsTarget{config: config}
	defer target.close()
	if err := target.inspect(ctx); err != nil {
		return Result{}, err
	}
	result := Result{Operation: config.Operation, DryRun: !config.Apply, DiskGUID: config.DiskGUID,
		ESPPartUUID: config.ESPPartUUID, CachePartUUID: config.CachePartUUID, WindowsPartUUID: config.WindowsPartUUID,
		WindowsDiskGUID: target.childLayout.id, ActivePath: ActivePath, BasePath: config.basePath()}
	var err error
	switch config.Operation {
	case Register:
		result.ReceiptPath = ReceiptPath
		const windowsBootApplication = 16
		if err := verifyX64EFI(target.windows.volumeName, sourceEFI, pe.IMAGE_SUBSYSTEM_EFI_APPLICATION); err != nil {
			return Result{}, err
		}
		if err := verifyX64EFI(target.windows.volumeName, `\Windows\System32\winload.efi`, windowsBootApplication); err != nil {
			return Result{}, err
		}
		if !config.Apply {
			_, err = target.hasBCD()
		} else {
			result.Receipt, err = register(ctx, config, bootVolumes{target.esp.volumeName, target.cache.volumeName, target.windows.volumeName}, target)
		}
	case ApproveOffline:
		result.ReceiptPath = OfflineReceiptPath
		result.OfflineReceipt, err = approveOffline(ctx, config, target)
	case Export:
		result.ReceiptPath = target.exportPath() + `\receipt.json`
		result.ExportReceipt, err = target.export(ctx)
	}
	return result, err
}
