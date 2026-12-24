package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"time"
	"unicode/utf8"

	"clouddesktop/cloudos/core/internal/nativegate"
)

const maxFactoryHelperOutput = 4096

var factoryBootNumber = regexp.MustCompile(`^[0-9A-F]{4}$`)
var factoryRecoveryName = regexp.MustCompile(`^recovery-[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}\.vhdx$`)
var factorySealGeneration = regexp.MustCompile(`^[0-9a-f]{64}$`)

type factoryHelperResult struct {
	SchemaVersion  int             `json:"schemaVersion"`
	SystemID       string          `json:"systemId"`
	Name           string          `json:"name"`
	Mode           string          `json:"mode"`
	Verification   string          `json:"verification"`
	WindowsBoot    string          `json:"windowsBoot"`
	BootNext       string          `json:"bootNext,omitempty"`
	CacheBusy      *bool           `json:"cacheBusy"`
	Recovery       string          `json:"recovery,omitempty"`
	SealGeneration json.RawMessage `json:"sealGeneration,omitempty"`
}

type factoryHandoffAudit struct {
	SchemaVersion  int    `json:"schemaVersion"`
	Event          string `json:"event"`
	RecordedAt     string `json:"recordedAt"`
	SystemID       string `json:"systemId"`
	Mode           string `json:"mode"`
	Recovery       string `json:"recovery,omitempty"`
	BootNext       string `json:"bootNext"`
	Verification   string `json:"verification"`
	SealGeneration string `json:"sealGeneration"`
}

func acceptFactoryHelperResult(system, verb string, data []byte, recordedAt time.Time, audit func([]byte) error) error {
	invalid := errors.New("出厂桌面 helper 未返回有效回执；未请求重启，请联系管理员核对 BootNext")
	var result factoryHelperResult
	if len(data) > maxFactoryHelperOutput || !utf8.Valid(data) || nativegate.StrictJSON(data, &result) != nil ||
		!validNativeID(system) || result.SystemID != system ||
		result.Mode != verb || !factoryBootNumber.MatchString(result.WindowsBoot) || result.CacheBusy == nil {
		return invalid
	}
	if verb == "status" {
		if result.SchemaVersion != 1 || result.Verification != "identity" || result.SealGeneration != nil ||
			result.Recovery != "" || result.BootNext != "" && !factoryBootNumber.MatchString(result.BootNext) {
			return invalid
		}
		if result.BootNext != "" {
			return errors.New("固件已有 BootNext；未安排启动，请联系管理员核对")
		}
		if *result.CacheBusy {
			return errors.New("WINCACHE 正在使用；当前不能安全启动")
		}
		return nil
	}
	var generation string
	if result.SchemaVersion != 2 || result.Verification != "sealed-metadata" ||
		json.Unmarshal(result.SealGeneration, &generation) != nil || !factorySealGeneration.MatchString(generation) ||
		*result.CacheBusy || result.BootNext != result.WindowsBoot || audit == nil ||
		!(verb == "keep" && result.Recovery == "" || verb == "restore" && factoryRecoveryName.MatchString(result.Recovery)) {
		return invalid
	}
	entry, err := json.Marshal(factoryHandoffAudit{
		SchemaVersion: result.SchemaVersion, Event: "boot-handoff-verified", RecordedAt: recordedAt.UTC().Format(time.RFC3339Nano), SystemID: result.SystemID, Mode: result.Mode,
		Recovery: result.Recovery, BootNext: result.BootNext, Verification: result.Verification, SealGeneration: generation,
	})
	if err != nil {
		return err
	}
	if err = audit(entry); err != nil {
		return fmt.Errorf("Windows BootNext 已读回，但无法保存启动事务回执；未请求重启，请联系管理员：%w", err)
	}
	return nil
}

func persistFactoryHandoff(dir, verb string, entry []byte) error {
	switch verb {
	case "keep", "restore", "baseline-start", "baseline-update", "baseline-resume", "baseline-persist", "baseline-persist-resume", "baseline-repair":
	default:
		return errors.New("invalid factory audit operation")
	}
	if dir == "" || len(entry) == 0 || len(entry) > maxFactoryHelperOutput {
		return errors.New("invalid factory audit record")
	}
	file, err := os.CreateTemp(dir, ".factory-handoff-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err = file.Write(append(entry, '\n')); err != nil {
		return errors.Join(err, file.Close())
	}
	if err = errors.Join(file.Sync(), file.Close()); err != nil {
		return err
	}
	if err = os.Rename(file.Name(), filepath.Join(dir, "last-"+verb+".json")); err != nil {
		return err
	}
	return nativegate.SyncDir(dir)
}

const factoryRepairHandoffName = "last-baseline-repair.json"
const factoryRepairHistoryName = "repair-history.json"

func takeFactoryRepairHandoff(dir string) (bool, error) {
	if dir == "" {
		return false, nil
	}
	pending := filepath.Join(dir, factoryRepairHandoffName)
	if os.Getenv("CLOUDOS_FLEET_INVENTORY") == "1" {
		_, err := os.Lstat(pending)
		if os.IsNotExist(err) {
			return false, nil
		}
		return err == nil, err
	}
	err := os.Rename(pending, filepath.Join(dir, factoryRepairHistoryName))
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nativegate.SyncDir(dir)
}
