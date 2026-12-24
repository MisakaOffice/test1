package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"clouddesktop/cloudos/core/internal/factorynative"
	"clouddesktop/cloudos/core/internal/imagebundle"
	cloudruntime "clouddesktop/cloudos/core/internal/runtime"
	"clouddesktop/cloudos/core/internal/systemcatalog"
)

func instanceMedia(ctx context.Context, op string, args map[string]json.RawMessage) (any, error) {
	if res, handled, err := multiosMediaRequest(ctx, op, args); handled {
		return res, err
	}
	if op == "pool-p3-check" || op == "pool-p3-start" {
		return p3StartRequest(ctx, op, args)
	}
	if op == "pool-inventory" && len(args) == 0 {
		snapshot, err := factorynative.InstanceInventory(ctx)
		if err == nil {
			scheduleInventoryPrewarm(snapshot)
		}
		return snapshot, err
	}
	if op == "pool-recover" {
		if kind, _ := maintenanceText(args, "kind"); kind == "linux-v1" {
			id, err := maintenanceText(args, "instanceId")
			if len(args) != 2 || err != nil || !recoveryInstanceID.MatchString(id) || strings.Trim(id, "0") == "" {
				return nil, errors.New("请选择需要恢复的 Linux 实例")
			}
			if err := factorynative.RecoverP3Instance(ctx, id); err != nil {
				return nil, err
			}
			return map[string]string{"instanceId": id, "status": "recovered"}, nil
		}
		return recoverInstancePool(ctx, args, factorynative.WithInstancePool)
	}
	var result any
	if op == "pool-inspect" || op == "pool-deploy-boot" {
		id, err := maintenanceText(args, "instanceId")
		if _, present := args["source"]; present && op == "pool-inspect" {
			source, sourceErr := maintenanceText(args, "source")
			if len(args) != 2 || err != nil || !recoveryInstanceID.MatchString(id) || sourceErr != nil || source != "linux-p3" {
				return nil, errors.New("无效的 Linux 实例来源或 ID")
			}
			return factorynative.InspectP3Instance(ctx, id)
		}
		if len(args) != 1 || err != nil || !recoveryInstanceID.MatchString(id) {
			return nil, errors.New("请选择有效的系统实例")
		}
		if op == "pool-deploy-boot" {
			return factorynative.DeployInstanceBoot(ctx, id)
		}
		return factorynative.InspectInstance(ctx, id)
	}
	if op == "pool-list" && len(args) == 0 {
		return factorynative.ListInstances(ctx)
	}
	if op == "pool-delete" && len(args) == 1 || op == "pool-rename" && len(args) == 2 {
		err := factorynative.WithInstancePool(ctx, op != "pool-list", nil, func(catalog systemcatalog.Catalog, _ factorynative.InstancePreparation, _ string) error {
			if op != "pool-list" {
				id, err := maintenanceText(args, "instanceId")
				if err != nil {
					return err
				}
				switch op {
				case "pool-delete":
					if clearErr := factorynative.ClearDefaultBootForInstanceLocked(ctx, id, "windows"); clearErr != nil {
						return clearErr
					}
					err = catalog.Delete(id)
					if err == nil {
						_ = factorynative.ReleasePersonalDataDiskBindings(ctx, id)
					}
				case "pool-rename":
					var name string
					name, err = maintenanceText(args, "name")
					if err == nil {
						err = catalog.Rename(id, name)
					}
					if err == nil {
						err = factorynative.RefreshDefaultBootLabel(ctx, id, name)
					}
				}
				if err != nil {
					return err
				}
			}
			snapshot, err := catalog.List()
			result = snapshot
			return err
		})
		return result, err
	}
	if op == "pool-devices" && len(args) == 0 {
		devices, err := cloudruntime.ListPortableDevices(ctx)
		if devices == nil {
			devices = []cloudruntime.ImportMediaDevice{}
		}
		return devices, err
	}
	device, err := maintenanceText(args, "device")
	if err != nil {
		return nil, err
	}
	if op == "pool-files" && len(args) == 1 {
		files, err := cloudruntime.ListPortableFiles(ctx, device)
		if files == nil {
			files = []cloudruntime.PortableFile{}
		}
		return files, err
	}
	file, err := maintenanceText(args, "file")
	if err != nil {
		return nil, err
	}
	name, err := maintenanceText(args, "name")
	if err != nil || strings.TrimSpace(name) == "" {
		return nil, errors.New("需要系统名称")
	}
	var token string
	withMedia := cloudruntime.WithPortablePreviewInput
	switch {
	case op == "pool-preview" && len(args) == 3:
	case op == "pool-add" && len(args) == 4:
		token, err = maintenanceText(args, "token")
		if err != nil {
			return nil, err
		}
		withMedia = cloudruntime.WithPortableInput
	default:
		return nil, errors.New("无效的系统导入请求")
	}
	err = withMedia(ctx, device, file, func(reader io.ReaderAt, size int64) error {
		if linuxResult, matched, linuxErr := linuxMedia(ctx, op, device, file, name, token, reader, size, withInstalledLinuxMedia); matched || linuxErr != nil {
			result = linuxResult
			return linuxErr
		}
		source := imagebundle.Source{Reader: reader, Size: size}
		manifest, err := imagebundle.Preview(ctx, source, imagebundle.Options{})
		if err != nil {
			return err
		}
		media := windowsMediaImport{device: device, file: file, name: name, source: source, manifest: manifest}
		return factorynative.WithInstancePool(ctx, op == "pool-add", &manifest, func(catalog systemcatalog.Catalog, prepare factorynative.InstancePreparation, bootNote string) error {
			result, err = media.inPool(ctx, op, token, catalog, prepare, bootNote)
			return err
		})
	})
	return result, err
}

type windowsMediaImport struct {
	device, file, name string
	source             imagebundle.Source
	manifest           imagebundle.Manifest
}

func (media windowsMediaImport) inPool(ctx context.Context, op, token string, catalog systemcatalog.Catalog, prepare factorynative.InstancePreparation, bootNote string) (map[string]any, error) {
	storageOnly := prepare == nil
	manifest := media.manifest
	data, err := json.Marshal([]any{"cloudos/add-instance/v2", media.device, media.file, media.name, media.source.Size, manifest, storageOnly})
	if err != nil {
		return nil, err
	}
	expected := fmt.Sprintf("%x", sha256.Sum256(data))
	if op == "pool-preview" {
		bytes := manifest.V0.Size
		if manifest.V1 != nil {
			bytes += manifest.V1.Size
		}
		return map[string]any{"token": expected, "sourceSystem": manifest.SystemID, "slot": manifest.DefaultSlot, "bytes": bytes, "bootNote": bootNote, "storageOnly": storageOnly}, nil
	}
	if token != expected {
		return nil, errors.New("映像、设备或启动准备条件已变化，请重新预览")
	}
	instance, err := catalog.ImportPreparedWindowsBundle(ctx, media.source, manifest, media.name, prepare)
	if err != nil {
		return nil, err
	}
	return map[string]any{"instanceId": instance.InstanceID, "name": instance.Name, "storageOnly": storageOnly}, nil
}
