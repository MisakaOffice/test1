package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"clouddesktop/cloudos/core/internal/baseline"
	"clouddesktop/cloudos/core/internal/bootpolicy"
	"clouddesktop/cloudos/core/internal/nativegate"
	cloudosruntime "clouddesktop/cloudos/core/internal/runtime"
	"clouddesktop/shared/vhdhandoff"
)

const (
	factoryNativeConfigPath   = "/etc/tci/factory-native.json"
	factoryNativeNamePath     = "/etc/tci/factory-native-name.json"
	lanFirstInstallPolicyPath = "/etc/tci/lan-first-install.json"
	nativeConfigPath          = "/etc/tci/native-vhdx.json"
	volumeConfigPath          = "/etc/tci/desktop-volume.json"
	factoryNativeHelperPath   = "/usr/local/libexec/cloudos-factory-native"
	factoryStateParent        = "/var/lib"
	factoryStateName          = "cloudos-factory-native"
	factoryStatePath          = factoryStateParent + "/" + factoryStateName
	factoryBaselineKey        = "baseline-catalog.key"
)

type factoryNativeProfile struct {
	SchemaVersion int    `json:"schemaVersion"`
	SystemID      string `json:"systemId"`
	Name          string `json:"name"`
	MachineUUID   string `json:"machineUuid"`
	DiskGUID      string `json:"diskGuid"`
	ESPPartUUID   string `json:"espPartUuid"`
	CachePartUUID string `json:"cachePartUuid"`
	BaseSHA256    string `json:"baseSha256"`
	BlankSHA256   string `json:"blankSha256"`
}

func selectDesktopRegistration(lstat func(string) (os.FileInfo, error)) (string, error) {
	var selected string
	for _, path := range []string{factoryNativeConfigPath, nativeConfigPath, volumeConfigPath} {
		_, err := lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("无法确认桌面登记：%w", err)
		}
		if selected != "" {
			return "", errors.New("检测到冲突的桌面登记，请联系管理员；不会切换到其他启动方式")
		}
		selected = path
	}
	if selected != factoryNativeConfigPath {
		if versioned, err := factoryBaselineState(factoryStatePath, lstat); versioned || err != nil {
			return "", errors.New("发现映像还原点迁移记录，但缺少出厂桌面登记；禁止使用旧版启动方式")
		}
		if _, err := lstat(lanFirstInstallPolicyPath); err == nil {
			return "", nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("无法确认局域网首装状态；禁止使用旧版启动方式：%w", err)
		}
	}
	return selected, nil
}

func factoryBaselineState(dir string, lstat func(string) (os.FileInfo, error)) (bool, error) {
	if dir == "" {
		return false, nil
	}
	_, err := lstat(filepath.Join(dir, baseline.CatalogName))
	if err == nil {
		return true, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return true, fmt.Errorf("无法确认映像还原点目录，禁止旧版启动：%w", err)
	}
	if _, err := lstat(filepath.Join(dir, factoryBaselineKey)); !errors.Is(err, os.ErrNotExist) {
		return true, errors.New("映像还原点目录缺失，且已有迁移密钥或无法确认密钥；请联系管理员，禁止旧版启动")
	}
	return false, nil
}

func decodeFactoryNativeProfile(data []byte) (factoryNativeProfile, error) {
	var profile factoryNativeProfile
	var fields map[string]json.RawMessage
	if len(data) > 8192 || !utf8.Valid(data) || nativegate.StrictJSON(data, &fields) != nil {
		return profile, errors.New("无效的出厂桌面登记 JSON")
	}
	keys := [...]string{"schemaVersion", "systemId", "name", "machineUuid", "diskGuid", "espPartUuid", "cachePartUuid", "baseSha256", "blankSha256"}
	if len(fields) != len(keys) {
		return profile, errors.New("出厂桌面登记字段不匹配")
	}
	for _, key := range keys {
		if _, ok := fields[key]; !ok {
			return profile, fmt.Errorf("出厂桌面登记缺少字段 %s", key)
		}
	}
	if json.Unmarshal(data, &profile) != nil || profile.SchemaVersion != 1 || !validNativeID(profile.SystemID) ||
		profile.Name == "" || len(profile.Name) > 256 || strings.TrimSpace(profile.Name) != profile.Name ||
		strings.ContainsRune(profile.Name, utf8.RuneError) || strings.ContainsFunc(profile.Name, unicode.IsControl) {
		return factoryNativeProfile{}, errors.New("出厂桌面登记的版本、系统标识或名称无效")
	}
	seen := map[string]bool{"ffffffff-ffff-ffff-ffff-ffffffffffff": true}
	for _, value := range []string{profile.MachineUUID, profile.DiskGUID, profile.ESPPartUUID, profile.CachePartUUID} {
		id := strings.ToLower(value)
		if !vhdhandoff.ValidUUID(id) || seen[id] {
			return factoryNativeProfile{}, errors.New("出厂桌面登记的设备标识无效或冲突")
		}
		seen[id] = true
	}
	for _, digest := range []string{profile.BaseSHA256, profile.BlankSHA256} {
		if _, err := hex.DecodeString(digest); len(digest) != sha256.Size*2 || err != nil || digest == strings.Repeat("0", sha256.Size*2) {
			return factoryNativeProfile{}, errors.New("出厂桌面登记的 SHA-256 无效")
		}
	}
	if strings.EqualFold(profile.BaseSHA256, profile.BlankSHA256) {
		return factoryNativeProfile{}, errors.New("根还原点与空子盘不得使用同一 SHA-256")
	}
	return profile, nil
}

func (profile factoryNativeProfile) binding() string {
	return bootpolicy.Binding(profile.SystemID, profile.MachineUUID, profile.DiskGUID, profile.ESPPartUUID, profile.CachePartUUID, profile.BaseSHA256, profile.BlankSHA256)
}

func (profile factoryNativeProfile) systemRecord() cloudosruntime.SystemRecord {
	return cloudosruntime.SystemRecord{ID: profile.SystemID, Name: profile.Name, OSType: "windows", BootMode: "UEFI", MaterializationMode: "factory-native"}
}

type factoryNativeName struct {
	SchemaVersion int    `json:"schemaVersion"`
	SystemID      string `json:"systemId"`
	Name          string `json:"name"`
}

func validFactoryDisplayName(name string) bool {
	return name != "" && len(name) <= 256 && strings.TrimSpace(name) == name && utf8.ValidString(name) &&
		!strings.ContainsRune(name, utf8.RuneError) && !strings.ContainsFunc(name, unicode.IsControl)
}

func decodeFactoryNativeName(data []byte, systemID string) (string, error) {
	var override factoryNativeName
	if len(data) > 4096 || nativegate.StrictJSON(data, &override) != nil || override.SchemaVersion != 1 ||
		override.SystemID != systemID || !validFactoryDisplayName(override.Name) {
		return "", errors.New("出厂桌面显示名称记录无效")
	}
	return override.Name, nil
}

func encodeFactoryNativeName(systemID, name string) ([]byte, error) {
	if !validNativeID(systemID) || !validFactoryDisplayName(name) {
		return nil, errors.New("系统名称无效：不能为空、不能含控制字符或首尾空白，且不超过 256 字节")
	}
	return json.Marshal(factoryNativeName{SchemaVersion: 1, SystemID: systemID, Name: name})
}

func discoverWithFactory(factory func() (*cloudosruntime.SystemRecord, error), legacy func() (any, error)) (any, error) {
	record, err := factory()
	if err != nil {
		return nil, err
	}
	if record == nil {
		return legacy()
	}
	return map[string]any{"systems": []cloudosruntime.SystemRecord{*record}, "snapshots": []any{}, "disks": []any{}}, nil
}

func factoryNativeCommand(ctx context.Context, verb string) (*exec.Cmd, error) {
	if _, err := factoryNativeVerbAllowed(verb); err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, factoryNativeHelperPath, verb)
	cmd.Env = []string{"LC_ALL=C", "PATH=/usr/sbin:/usr/bin:/sbin:/bin"}
	cmd.Dir = "/"
	cmd.WaitDelay = time.Second
	return cmd, nil
}

// factoryRebindsProfile reports helper verbs that rewrite /etc/tci/factory-native.json
// (the V0 digest changes), so the desktop policy files must follow the new binding.
func factoryRebindsProfile(verb string) bool {
	return verb == "baseline-compact-base" || verb == "baseline-compact-base-rollback"
}

func factoryNativeVerbAllowed(verb string) (bool, error) {
	switch verb {
	case "status", "protocol", "keep-v2", "restore-v2", "baseline-status", "baseline-boot-status", "baseline-start", "baseline-update",
		"baseline-persist", "baseline-persist-resume", "baseline-persist-publish", "baseline-persist-discard",
		"baseline-resume", "baseline-publish", "baseline-discard", "baseline-rollback", "baseline-repair", "baseline-reclaim-orphans",
		"baseline-compact-base", "baseline-compact-base-rollback":
		return true, nil
	default:
		return false, errors.New("无效的出厂桌面 helper 操作")
	}
}

func runFactoryHelperProtocol(verb string, run func(string) ([]byte, error)) ([]byte, error) {
	switch verb {
	case "status":
		return run(verb)
	case "keep", "restore":
	default:
		return nil, errors.New("无效的出厂桌面 helper 操作")
	}
	probe, err := run("protocol")
	if err != nil {
		return nil, fmt.Errorf("无法确认出厂桌面 helper 支持 v2 启动协议；未执行启动操作：%w", err)
	}
	var fields map[string]json.RawMessage
	if len(probe) > maxFactoryHelperOutput || !utf8.Valid(probe) || nativegate.StrictJSON(probe, &fields) != nil || len(fields) != 2 ||
		!bytes.Equal(bytes.TrimSpace(fields["handoffSchemaVersion"]), []byte(`2`)) ||
		!bytes.Equal(bytes.TrimSpace(fields["handoffVerification"]), []byte(`"sealed-metadata"`)) {
		return nil, errors.New("出厂桌面 helper 不支持 v2 启动协议；未执行启动操作，请更新配套 helper")
	}
	return run(verb + "-v2")
}
