package factorynative

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"

	"clouddesktop/cloudos/core/internal/disklayout"
)

var instanceManagerHash string

func verifyStandaloneManager(data []byte, digest string) error {
	if digest == "" || fmt.Sprintf("%x", sha256.Sum256(data)) != digest {
		return errors.New("Windows 启动管理器与安装介质的校验值不一致")
	}
	return checkMicrosoftEFI(data)
}

func standaloneProfile(id disklayout.Identity, disk gpt) (profile, error) {
	if err := validatePartitionTypes(disk, espType, msrType, linuxType, basicType); err != nil {
		return profile{}, err
	}
	if !strings.EqualFold(disk.id.String(), id.DiskGUID) || !strings.EqualFold(disk.parts[0].id.String(), id.ESPPARTUUID) ||
		!strings.EqualFold(disk.parts[2].id.String(), id.CloudPARTUUID) || !strings.EqualFold(disk.parts[3].id.String(), id.CachePARTUUID) {
		return profile{}, errors.New("Windows 启动目标与本机安装登记不一致")
	}
	registered := profile{disk: disk.id, esp: disk.parts[0].id, cache: disk.parts[3].id}
	return registered, validateBCDGPT(registered)
}
