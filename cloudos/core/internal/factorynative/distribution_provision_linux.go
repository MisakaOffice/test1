package factorynative

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"clouddesktop/cloudos/core/internal/imagerelease"
	"clouddesktop/cloudos/core/internal/vhdx"
)

func ProvisionBlankDistribution(ctx context.Context, request BlankDistributionProvision) (DistributionState, error) {
	var empty DistributionState
	if os.Getuid() != 0 || os.Geteuid() != 0 || !imagerelease.ValidSystemID(request.SystemID) {
		return empty, errors.New("local first-install provisioning needs root and a valid system ID")
	}
	diskID, err := vhdx.ParseGUID(request.ConfirmDiskGUID)
	if err != nil || diskID.IsZero() || !strings.EqualFold(diskID.String(), request.ConfirmDiskGUID) {
		return empty, errors.New("confirm the installed CloudOS disk by its exact GPT disk GUID")
	}
	localDMI, err := readText("/sys/class/dmi/id/product_uuid")
	if err != nil {
		return empty, err
	}
	machine, err := vhdx.ParseGUID(localDMI)
	if err != nil || machine.IsZero() || allBytes(machine[:], 0xff) {
		return empty, errors.New("invalid local DMI machine identity")
	}
	manager, err := importDistributionAsset(request.BootManager, request.BootManagerSHA256)
	if err != nil {
		return empty, err
	}
	if err := checkMicrosoftEFI(manager); err != nil {
		return empty, err
	}
	bcd, err := importDistributionAsset(request.BCDTemplate, request.BCDTemplateSHA256)
	if err != nil {
		return empty, err
	}
	template, origin, err := distributionTemplate(bcd)
	if err != nil {
		return empty, err
	}
	target := profile{systemID: request.SystemID, name: request.Name, machine: machine, disk: diskID}
	return withNativeLock(ctx, target, func() (DistributionState, error) {
		disk, err := findDiskMode(ctx, target, true)
		if err != nil || !disk.installed {
			return empty, errors.Join(errors.New("must provision from the verified installed CloudOS P3"), err)
		}
		target.esp, target.cache = disk.table.parts[0].id, disk.table.parts[3].id
		policy := blankPolicy{target: target, template: origin, managerHash: request.BootManagerSHA256, bcdHash: request.BCDTemplateSHA256}
		if _, err := localizeBCD(template, origin, target); err != nil {
			return empty, err
		}
		data, err := json.Marshal(blankPolicyDocument{SchemaVersion: 1, SystemID: target.systemID, Name: target.name,
			MachineUUID: machine.String(), DiskGUID: diskID.String(), ESPPartUUID: target.esp.String(), CachePartUUID: target.cache.String(),
			TemplateDiskGUID: origin.disk.String(), TemplateESP: origin.esp.String(), TemplateCache: origin.cache.String(),
			BootManagerSHA256: request.BootManagerSHA256, BCDTemplateSHA256: request.BCDTemplateSHA256})
		if err != nil {
			return empty, err
		}
		if decoded, err := parseBlankDistributionPolicy(data); err != nil || decoded != policy {
			return empty, errors.Join(errors.New("unable to validate generated first-install policy"), err)
		}
		blank, err := identifyBlankDistributionWithAssets(ctx, policy, false)
		if err != nil {
			return empty, err
		}
		if _, err := os.Lstat(blankPolicyPath); !errors.Is(err, os.ErrNotExist) {
			return empty, errors.New("first-install policy already exists or cannot be checked")
		}
		if err := ctx.Err(); err != nil {
			return empty, err
		}
		if err := os.Mkdir(blankAssetPath, 0700); err != nil {
			return empty, err
		}
		for _, item := range []struct {
			name string
			data []byte
		}{{"bootmgfw.efi", manager}, {"BCD", bcd}} {
			if err := writeNewLocalFile(filepath.Join(blankAssetPath, item.name), item.data); err != nil {
				return empty, err
			}
		}
		if _, _, err := blank.bootAssets(); err != nil {
			return empty, err
		}
		if err := writeNewLocalFile(blankPolicyPath, data); err != nil {
			return empty, err
		}
		return blank.status(), nil
	})
}

func importDistributionAsset(path, digest string) ([]byte, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || !validSealGeneration(digest) {
		return nil, errors.New("each boot asset needs a canonical absolute path and known lowercase SHA-256")
	}
	data, err := readLocalDistributionFile(path, 16*mib)
	if err != nil {
		return nil, err
	}
	if fmt.Sprintf("%x", sha256.Sum256(data)) != digest {
		return nil, errors.New("local boot asset failed its SHA-256 pin")
	}
	return data, nil
}
