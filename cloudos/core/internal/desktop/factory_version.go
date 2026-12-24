package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"clouddesktop/cloudos/core/internal/factorynative"
	"clouddesktop/cloudos/core/internal/imagerelease"
	"clouddesktop/cloudos/core/internal/nativegate"
)

const (
	repairScheduledMessage = "检测到 Windows 上次未正常关机，正在自动修复：电脑将先进入 Windows 完成磁盘修复并自动重启，随后自动启动系统。"
	repairCompletedMessage = "自动修复完成，正在启动系统…"
	repairFailedMessage    = "自动修复未能完成，请进入 Windows 正常关机后重试。"
)

func imageHelperVerb(operation string) string {
	switch operation {
	case "update":
		return "baseline-update"
	case "resume":
		return "baseline-resume"
	case "publish":
		return "baseline-publish"
	case "discard":
		return "baseline-discard"
	case "persist-publish", "persist-discard":
		return "baseline-" + operation
	case "rollback":
		return "baseline-rollback"
	case "reclaim":
		return "baseline-reclaim-orphans"
	case "compact-base":
		return "baseline-compact-base"
	case "compact-base-rollback":
		return "baseline-compact-base-rollback"
	default:
		return ""
	}
}

// versionReceipt is the helper receipt plus the storage/reclaim extension
// fields that baseline-status and baseline-reclaim-orphans may carry.
type versionReceipt struct {
	factorynative.VersionResult
	Storage        *StorageSummary `json:"storage,omitempty"`
	StorageWarning string          `json:"storageWarning,omitempty"`
	ReclaimedFiles []string        `json:"reclaimedFiles,omitempty"`
	CompactedBytes uint64          `json:"compactedBytes,omitempty"`
	ReclaimedBytes uint64          `json:"reclaimedBytes,omitempty"`
	SkippedFiles   []string        `json:"skippedFiles,omitempty"`
}

func (ctl FactoryController) doVersioned(ctx context.Context, req Request) (Reply, error) {
	reply := Reply{
		SystemID: ctl.SystemID, Mode: "restore", Baseline: FactoryBaselineID, Snapshots: []Snapshot{},
		FactoryBaseline: &FactoryBaseline{ID: FactoryBaselineID, Name: "映像还原点"},
	}
	if req.Action == "desktop-mode" && (req.Mode == "restore" && req.Snapshot != FactoryBaselineID) {
		return Reply{}, errors.New("映像还原点系统只能还原到当前默认还原点")
	}
	var repairTaken bool
	var repairErr error
	if req.Action == "desktop-status" && ctl.TakeRepairHandoff != nil {
		repairTaken, repairErr = ctl.TakeRepairHandoff()
		if repairErr != nil {
			repairTaken = false
		}
	}
	statusReason := func(reason string) string {
		if repairErr == nil {
			return reason
		}
		note := fmt.Sprintf("无法处理自动修复握手记录：%v", repairErr)
		if reason == "" {
			return note
		}
		return reason + "；" + note
	}
	fail := func(err error) (Reply, error) {
		if req.Action == "desktop-status" {
			reply.Reason = statusReason(err.Error())
			if repairTaken {
				reply.Repair = &RepairState{Phase: "failed", Message: repairFailedMessage}
			}
			return reply, nil
		}
		return Reply{}, err
	}
	var verb string
	switch req.Action {
	case "desktop-status":
		verb = "baseline-status"
	case "desktop-start", "desktop-mode":
		verb = "baseline-start"
	case "desktop-image":
		verb = imageHelperVerb(req.Operation)
	default:
		return fail(errors.New("映像还原点已迁移；不再支持快照操作"))
	}
	if ctl.StateError != nil {
		return fail(ctl.StateError)
	}
	policy := factoryMode{SchemaVersion: 1, Binding: ctl.Binding, Mode: "restore"}
	var store *storage
	if ctl.Directory != "" {
		var err error
		store, err = openStore(ctl.Directory, ctl.SystemID, ctl.Binding)
		if err != nil {
			return fail(err)
		}
		defer store.root.Close()
		if err = store.loadMode(versionPolicyFile, &policy); err != nil {
			return fail(err)
		}
	} else if req.Action == "desktop-mode" {
		return fail(errors.New("映像还原点的启动策略目录不可用"))
	}
	reply.Mode = policy.Mode
	boots := versionBoots(verb)
	if ctl.RunVersionHelper == nil || boots && ctl.PersistVersionHandoff == nil {
		return fail(errors.New("映像还原点运行环境不可用；不会修改映像或请求重启"))
	}
	runReceipt := func(command string) (versionReceipt, error) {
		data, err := ctl.RunVersionHelper(ctx, command)
		if err != nil {
			return versionReceipt{}, err
		}
		return decodeVersionReceipt(data, ctl.SystemID, command)
	}
	run := func(command string) (factorynative.VersionResult, error) {
		receipt, err := runReceipt(command)
		return receipt.VersionResult, err
	}
	handoff := func(command string, result factorynative.VersionResult) error {
		entry, err := json.Marshal(result)
		if err == nil {
			err = ctl.PersistVersionHandoff(command, entry)
		}
		if err != nil {
			return fmt.Errorf("Windows BootNext 已读回，但无法保存启动事务回执；未请求重启，请联系管理员：%w", err)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := ctl.Reboot(ctx); err != nil {
			return fmt.Errorf("已确认 Windows 为下次启动项，但重启失败；请勿重复点击，先检查电源操作：%w", err)
		}
		return nil
	}
	describe := func(result versionReceipt) {
		reply.FactoryBaseline.Name = result.Version
		if result.Persistent {
			reply.Mode = "keep"
		}
		reply.ImageUpdates = &ImageUpdates{Version: result.Version, Draft: result.Draft, Persistent: result.Persistent, Previous: result.Previous, UpdateWorkflowNoGrant: true, DebugNoGrant: true,
			LineageID: result.LineageID, V0SHA256: result.V0SHA256, ContentSHA256: result.ContentSHA256,
			PublishedRevision: result.PublishedRevision, PublishedReleaseID: result.PublishedReleaseID, Storage: result.Storage, StorageWarning: result.StorageWarning}
		if result.Action == "baseline-reclaim-orphans" {
			reply.ImageUpdates.Reclaimed = &ReclaimReport{Files: emptyIfNil(result.ReclaimedFiles), Bytes: result.ReclaimedBytes, Skipped: emptyIfNil(result.SkippedFiles)}
		}
		if result.Action == "baseline-compact-base" {
			reply.ImageUpdates.CompactedBytes = result.CompactedBytes
		}
	}
	var before versionReceipt
	if req.Action != "desktop-status" {
		var err error
		statusVerb := "baseline-status"
		if req.Action == "desktop-start" {
			statusVerb = "baseline-boot-status"
		}
		before, err = runReceipt(statusVerb)
		if err != nil {
			return fail(err)
		}
		if before.Persistent {
			reply.Mode = "keep"
		}
		if req.Action == "desktop-mode" {
			if req.Mode == "restore" && before.Persistent {
				return fail(errors.New("请选择合并或放弃当前系统盘更改，再切回还原模式"))
			}
			if req.Mode == "keep" && before.Draft {
				return fail(errors.New("请先处理原有更新草稿，不能将草稿用作持久工作盘"))
			}
			policy.Mode = req.Mode
			if _, err := store.publish(versionPolicyFile, policy); err != nil {
				return fail(fmt.Errorf("保存启动策略: %w", err))
			}
			reply.Mode = policy.Mode
			reply.Ready = true
			reply.Reason = before.MaintenanceWarning
			describe(before)
			return reply, nil
		}
		if req.Action == "desktop-start" && reply.Mode == "keep" {
			if before.Draft {
				return fail(errors.New("发现旧版更新草稿，已保留原盘。请先切回还原模式，再单独处理草稿"))
			}
			verb = "baseline-persist"
			if before.Persistent {
				verb = "baseline-persist-resume"
			}
		}
		resolving := verb == "baseline-persist-publish" || verb == "baseline-persist-discard"
		if req.Action == "desktop-image" && reply.Mode == "keep" && !resolving {
			return fail(errors.New("请先切回还原模式，再进行映像操作"))
		}
		if err := validateImageOperation(verb, before); err != nil {
			return fail(err)
		}
		if err := ctx.Err(); err != nil {
			return fail(err)
		}
		if resolving {
			if store == nil {
				return fail(errors.New("启动策略目录不可用，已保留持久工作盘"))
			}
			policy.Mode = "restore"
			if _, err := store.publish(versionPolicyFile, policy); err != nil {
				return fail(fmt.Errorf("保存还原策略: %w", err))
			}
			reply.Mode = policy.Mode
		}
	}
	result, err := runReceipt(verb)
	if err != nil {
		if req.Action == "desktop-start" && factorynative.IsRecoverableCacheMessage(err.Error()) {
			repair, repairErr := run("baseline-repair")
			if repairErr == nil && !matchesImageResult("baseline-repair", before.VersionResult, repair) {
				repairErr = errors.New("修复回执与操作前状态不符；未请求重启，请联系管理员核对还原点和 BootNext")
			}
			if repairErr == nil {
				repairErr = handoff("baseline-repair", repair)
			}
			if repairErr != nil {
				return fail(fmt.Errorf("%w；自动修复未能安排：%w", err, repairErr))
			}
			reply.Repair = &RepairState{Phase: "scheduled", Message: repairScheduledMessage}
			describe(before)
			return reply, nil
		}
		return fail(err)
	}
	if req.Action != "desktop-status" && !matchesImageResult(verb, before.VersionResult, result.VersionResult) {
		return fail(errors.New("映像操作回执与操作前状态不符；未请求重启，请联系管理员核对还原点和 BootNext"))
	}
	if boots {
		if err := handoff(verb, result.VersionResult); err != nil {
			return fail(err)
		}
	}
	reply.Ready = true
	reply.Reason = result.MaintenanceWarning
	if req.Action == "desktop-status" {
		reply.Reason = statusReason(result.MaintenanceWarning)
		if repairTaken {
			reply.Repair = &RepairState{Phase: "completed", Message: repairCompletedMessage}
		}
	}
	describe(result)
	return reply, nil
}

func emptyIfNil(list []string) []string {
	if list == nil {
		return []string{}
	}
	return list
}

func matchesImageResult(verb string, before, after factorynative.VersionResult) bool {
	samePublished := after.PublishedGeneration == before.PublishedGeneration && after.PublishedRevision == before.PublishedRevision && after.PublishedReleaseID == before.PublishedReleaseID
	sameSelection := after.Version == before.Version && after.Previous == before.Previous
	switch verb {
	case "baseline-persist", "baseline-persist-resume":
		return samePublished && sameSelection && !before.Draft && !after.Draft && after.Persistent && before.Persistent == (verb == "baseline-persist-resume")
	case "baseline-persist-discard":
		return before.Persistent && !after.Persistent && !after.Draft && samePublished && sameSelection
	case "baseline-publish", "baseline-persist-publish":
		return (verb == "baseline-publish" && before.Draft || verb == "baseline-persist-publish" && before.Persistent) && !after.Persistent && !after.Draft && after.Version == "V1" && after.PublishedGeneration > before.PublishedGeneration &&
			(before.PublishedRevision == 0 && after.PublishedRevision <= 1 ||
				before.PublishedRevision != 0 && after.PublishedRevision == before.PublishedRevision+1 && after.PublishedReleaseID != before.PublishedReleaseID)
	case "baseline-rollback":
		return samePublished && after.Version == before.Previous && after.Previous == before.Version && after.Draft == before.Draft
	case "baseline-start", "baseline-repair", "baseline-reclaim-orphans", "baseline-compact-base", "baseline-compact-base-rollback":
		return samePublished && sameSelection && after.Draft == before.Draft && after.Persistent == before.Persistent
	default:
		return samePublished && sameSelection
	}
}

func validateImageOperation(verb string, before versionReceipt) error {
	switch verb {
	case "baseline-persist-publish", "baseline-persist-discard":
		if !before.Persistent || before.Draft {
			return errors.New("没有可处理的持久工作盘，请刷新后重试")
		}
		if verb == "baseline-persist-publish" && before.Version == "V0" && before.Previous == "V1" {
			return errors.New("当前更改来自 V0，不能覆盖已有的 V1 还原点")
		}
	case "baseline-update":
		if before.Draft {
			return errors.New("已有更新草稿，请继续、发布或放弃现有草稿")
		}
	case "baseline-resume", "baseline-publish", "baseline-discard":
		if !before.Draft {
			return errors.New("没有已登记的更新草稿")
		}
	case "baseline-rollback":
		if before.Previous == "" {
			return errors.New("没有可切换的另一还原点")
		}
	case "baseline-reclaim-orphans":
		if before.Draft {
			return errors.New("有更新草稿时不能清理空间，请先合并或放弃草稿")
		}
	case "baseline-compact-base":
		if before.Draft {
			return errors.New("有更新草稿时不能压缩母盘，请先合并或放弃草稿")
		}
		if before.Storage != nil && before.Storage.BaseDynamic {
			return errors.New("母盘已是动态格式，无需压缩")
		}
	case "baseline-compact-base-rollback":
		if before.Draft {
			return errors.New("有更新草稿时不能回退母盘压缩，请先合并或放弃草稿")
		}
	}
	return nil
}

func versionBoots(verb string) bool {
	return verb == "baseline-start" || verb == "baseline-update" || verb == "baseline-resume" || verb == "baseline-persist" || verb == "baseline-persist-resume"
}

var versionBoot = regexp.MustCompile(`^[0-9A-F]{4}$`)
var versionRelease = regexp.MustCompile(`^[0-9a-f]{64}$`)
var versionFamily = regexp.MustCompile(`^[0-9a-f]{32}$`)

var versionReceiptPath = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,254}$`)

func decodeVersionReceipt(data []byte, system, verb string) (versionReceipt, error) {
	var empty versionReceipt
	invalid := errors.New("出厂桌面 helper 未返回有效的两槽位回执；未请求重启，请联系管理员核对 BootNext 和配套 helper")
	verification := "sealed-metadata"
	switch verb {
	case "baseline-status", "baseline-boot-status":
		verification = "authenticated-catalog"
	case "baseline-publish", "baseline-persist-publish", "baseline-compact-base", "baseline-compact-base-rollback":
		verification = "offline-chain"
	case "baseline-repair":
		verification = "repair-handoff"
	case "baseline-start", "baseline-persist", "baseline-persist-resume", "baseline-persist-discard", "baseline-update", "baseline-resume", "baseline-discard", "baseline-rollback", "baseline-reclaim-orphans":
	default:
		return empty, invalid
	}
	var fields map[string]json.RawMessage
	maxReceipt := 4096
	if verb == "baseline-reclaim-orphans" {
		maxReceipt = 65536
	}
	if len(data) > maxReceipt || !utf8.Valid(data) || nativegate.StrictJSON(data, &fields) != nil {
		return empty, invalid
	}
	keys := []string{"schemaVersion", "systemId", "action", "version", "draft", "previous", "publishedGeneration", "verification"}
	persistentBoot := verb == "baseline-persist" || verb == "baseline-persist-resume"
	if raw, ok := fields["persistent"]; ok {
		if string(raw) != "true" || !persistentBoot && verb != "baseline-status" && verb != "baseline-boot-status" && verb != "baseline-repair" {
			return empty, invalid
		}
		keys = append(keys, "persistent")
	}
	_, hasRevision := fields["publishedRevision"]
	_, hasRelease := fields["publishedReleaseId"]
	if hasRevision != hasRelease {
		return empty, invalid
	}
	if hasRelease {
		keys = append(keys, "publishedRevision", "publishedReleaseId")
	}
	_, hasIdentity := fields["lineageId"]
	if hasIdentity && hasRelease && verb == "baseline-status" {
		keys = append(keys, "lineageId", "v0Sha256", "contentSha256")
	}
	boots := versionBoots(verb)
	handsOff := boots || verb == "baseline-repair"
	if handsOff {
		keys = append(keys, "bootSlot", "bootNext")
	}
	if _, ok := fields["maintenanceWarning"]; ok && (boots || verb == "baseline-publish" || verb == "baseline-persist-publish") {
		keys = append(keys, "maintenanceWarning")
	}
	if _, ok := fields["storage"]; ok && verb == "baseline-status" {
		keys = append(keys, "storage")
	}
	if _, ok := fields["storageWarning"]; ok && verb == "baseline-status" {
		keys = append(keys, "storageWarning")
	}
	if _, ok := fields["compactedBytes"]; ok && verb == "baseline-compact-base" {
		keys = append(keys, "compactedBytes")
	}
	if _, ok := fields["maintenanceWarning"]; ok && (verb == "baseline-compact-base" || verb == "baseline-compact-base-rollback") {
		keys = append(keys, "maintenanceWarning")
	}
	if verb == "baseline-reclaim-orphans" {
		for _, key := range []string{"reclaimedFiles", "reclaimedBytes", "skippedFiles"} {
			if _, ok := fields[key]; ok {
				keys = append(keys, key)
			}
		}
	}
	if len(fields) != len(keys) {
		return empty, invalid
	}
	for _, key := range keys {
		if value, ok := fields[key]; !ok || bytes.Equal(value, []byte("null")) {
			return empty, invalid
		}
	}
	var result versionReceipt
	if json.Unmarshal(data, &result) != nil || result.SchemaVersion != factorynative.VersionReceiptSchema || result.SystemID != system || result.Action != verb ||
		result.Verification != verification || handsOff && !versionBoot.MatchString(result.BootNext) ||
		result.Persistent && result.Draft || persistentBoot && !result.Persistent {
		return empty, invalid
	}
	if hasIdentity && (!versionFamily.MatchString(result.LineageID) || strings.Trim(result.LineageID, "0") == "" || !versionRelease.MatchString(result.V0SHA256) || strings.Trim(result.V0SHA256, "0") == "" || !versionRelease.MatchString(result.ContentSHA256) || strings.Trim(result.ContentSHA256, "0") == "" || result.Version == "V0" && result.ContentSHA256 != result.V0SHA256) {
		return empty, invalid
	}
	if raw, ok := fields["storage"]; ok {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		var summary StorageSummary
		if decoder.Decode(&summary) != nil || !summary.valid() {
			return empty, invalid
		}
	}
	if len(result.ReclaimedFiles) > 1024 || len(result.SkippedFiles) > 1024 || result.ReclaimedBytes > 1<<60 ||
		result.CompactedBytes > 1<<60 ||
		!validReceiptPaths(result.ReclaimedFiles) || !validReceiptPaths(result.SkippedFiles) ||
		len(result.ReclaimedFiles) == 0 && result.ReclaimedBytes != 0 ||
		len(result.StorageWarning) > 400 || !utf8.ValidString(result.StorageWarning) || result.Storage != nil && result.StorageWarning != "" {
		return empty, invalid
	}
	if hasRelease && (result.PublishedGeneration == 0 || result.PublishedRevision == 0 || result.PublishedRevision > imagerelease.MaxRecords ||
		!versionRelease.MatchString(result.PublishedReleaseID) || result.PublishedReleaseID == "0000000000000000000000000000000000000000000000000000000000000000") {
		return empty, invalid
	}
	if result.PublishedGeneration == 0 {
		if result.Version != "V0" || result.Previous != "" {
			return empty, invalid
		}
	} else if result.PublishedGeneration > 999999999 ||
		!(result.Version == "V1" && result.Previous == "V0" || result.Version == "V0" && result.Previous == "V1") {
		return empty, invalid
	}
	switch verb {
	case "baseline-update", "baseline-resume":
		if !result.Draft {
			return empty, invalid
		}
	case "baseline-publish", "baseline-discard", "baseline-persist-publish", "baseline-persist-discard":
		if result.Draft || (verb == "baseline-publish" || verb == "baseline-persist-publish") && result.Version != "V1" {
			return empty, invalid
		}
	}
	if boots {
		want := result.Version
		if verb == "baseline-update" || verb == "baseline-resume" {
			want = "V0"
			if result.PublishedGeneration != 0 {
				want = "V1"
			}
		}
		if result.BootSlot != want {
			return empty, invalid
		}
	} else if verb == "baseline-repair" {
		if result.BootSlot != "V0" && result.BootSlot != "V1" || result.PublishedGeneration == 0 && result.BootSlot != "V0" {
			return empty, invalid
		}
	}
	return result, nil
}

func validReceiptPaths(list []string) bool {
	for _, name := range list {
		if !versionReceiptPath.MatchString(name) {
			return false
		}
	}
	return true
}
