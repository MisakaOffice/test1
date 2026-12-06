package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"clouddesktop/guestool/internal/factorynative"
	"clouddesktop/guestool/internal/imagebundle"
	cloudruntime "clouddesktop/guestool/internal/runtime"
	"clouddesktop/guestool/internal/systemcatalog"
)

func instanceMedia(ctx context.Context, op string, args map[string]json.RawMessage) (any, error) {
	if op == "pool-inventory" && len(args) == 0 {
		return factorynative.InstanceInventory(ctx)
	}
	if op == "pool-recover" {
		return recoverInstancePool(ctx, args, factorynative.WithInstancePool)
	}
	var result any
	if op == "pool-list" && len(args) == 0 || op == "pool-delete" && len(args) == 1 || op == "pool-rename" && len(args) == 2 {
		err := factorynative.WithInstancePool(ctx, op != "pool-list", nil, func(catalog systemcatalog.Catalog, _ factorynative.InstancePreparation, _ string) error {
			if op != "pool-list" {
				id, err := maintenanceText(args, "instanceId")
				if err != nil {
					return err
				}
				switch op {
				case "pool-delete":
					err = catalog.Delete(id)
				case "pool-rename":
					var name string
					name, err = maintenanceText(args, "name")
					if err == nil {
						err = catalog.Rename(id, name)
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
		source := imagebundle.Source{Reader: reader, Size: size}
		manifest, err := imagebundle.Preview(ctx, source, imagebundle.Options{})
		if err != nil {
			return err
		}
		data, err := json.Marshal([]any{"cloudos/add-instance/v1", device, file, name, size, manifest})
		if err != nil {
			return err
		}
		expected := fmt.Sprintf("%x", sha256.Sum256(data))
		if op == "pool-add" && token != expected {
			return errors.New("映像或所选设备已变化，请重新预览")
		}
		return factorynative.WithInstancePool(ctx, op == "pool-add", &manifest, func(catalog systemcatalog.Catalog, prepare factorynative.InstancePreparation, bootNote string) error {
			if op == "pool-preview" {
				bytes := manifest.V0.Size
				if manifest.V1 != nil {
					bytes += manifest.V1.Size
				}
				result = map[string]any{"token": expected, "sourceSystem": manifest.SystemID, "slot": manifest.DefaultSlot, "bytes": bytes, "bootNote": bootNote}
				return nil
			}
			instance, err := catalog.ImportPreparedWindowsBundle(ctx, source, manifest, name, prepare)
			if err == nil {
				result = map[string]string{"instanceId": instance.InstanceID, "name": instance.Name}
			}
			return err
		})
	})
	return result, err
}
