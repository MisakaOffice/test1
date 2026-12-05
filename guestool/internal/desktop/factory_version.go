package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"unicode/utf8"

	"clouddesktop/guestool/internal/factorynative"
	"clouddesktop/guestool/internal/imagerelease"
	"clouddesktop/guestool/internal/nativegate"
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
	case "rollback":
		return "baseline-rollback"
	default:
		return ""
	}
}

func (ctl FactoryController) doVersioned(ctx context.Context, req Request) (Reply, error) {
	reply := Reply{
		SystemID: ctl.SystemID, Mode: "restore", Baseline: FactoryBaselineID, Snapshots: []Snapshot{},
		FactoryBaseline: &FactoryBaseline{ID: FactoryBaselineID, Name: "映像基线"},
	}
	fail := func(err error) (Reply, error) {
		if req.Action == "desktop-status" {
			reply.Reason = err.Error()
			return reply, nil
		}
		return Reply{}, err
	}
	var verb string
	switch req.Action {
	case "desktop-status":
		verb = "baseline-status"
	case "desktop-start":
		verb = "baseline-start"
	case "desktop-image":
		verb = imageHelperVerb(req.Operation)
	default:
		return fail(errors.New("映像基线已迁移；不再支持切换启动模式或快照操作"))
	}
	if ctl.StateError != nil {
		return fail(ctl.StateError)
	}
	boots := versionBoots(verb)
	if ctl.RunVersionHelper == nil || boots && ctl.PersistVersionHandoff == nil {
		return fail(errors.New("映像基线运行环境不可用；不会修改映像或请求重启"))
	}
	run := func(command string) (factorynative.VersionResult, error) {
		data, err := ctl.RunVersionHelper(ctx, command)
		if err != nil {
			return factorynative.VersionResult{}, err
		}
		return decodeVersionReceipt(data, ctl.SystemID, command)
	}
	var before factorynative.VersionResult
	if req.Action == "desktop-image" || req.Action == "desktop-start" {
		var err error
		before, err = run("baseline-status")
		if err != nil {
			return fail(err)
		}
		if err := validateImageOperation(verb, before); err != nil {
			return fail(err)
		}
		if err := ctx.Err(); err != nil {
			return fail(err)
		}
	}
	result, err := run(verb)
	if err != nil {
		return fail(err)
	}
	if req.Action != "desktop-status" && !matchesImageResult(verb, before, result) {
		return fail(errors.New("映像操作回执与操作前状态不符；未请求重启，请联系管理员核对基线和 BootNext"))
	}
	if boots {
		entry, err := json.Marshal(result)
		if err == nil {
			err = ctl.PersistVersionHandoff(verb, entry)
		}
		if err != nil {
			return fail(fmt.Errorf("Windows BootNext 已读回，但无法保存启动事务回执；未请求重启，请联系管理员：%w", err))
		}
		if err := ctx.Err(); err != nil {
			return fail(err)
		}
		if err := ctl.Reboot(ctx); err != nil {
			return fail(fmt.Errorf("已确认 Windows 为下次启动项，但重启失败；请勿重复点击，先检查电源操作：%w", err))
		}
	}
	reply.Ready = true
	reply.Reason = result.MaintenanceWarning
	reply.FactoryBaseline.Name = result.Version
	reply.ImageUpdates = &ImageUpdates{Version: result.Version, Draft: result.Draft, Previous: result.Previous, UpdateWorkflowNoGrant: true, DebugNoGrant: true,
		PublishedRevision: result.PublishedRevision, PublishedReleaseID: result.PublishedReleaseID}
	return reply, nil
}

func matchesImageResult(verb string, before, after factorynative.VersionResult) bool {
	samePublished := after.PublishedGeneration == before.PublishedGeneration && after.PublishedRevision == before.PublishedRevision && after.PublishedReleaseID == before.PublishedReleaseID
	sameSelection := after.Version == before.Version && after.Previous == before.Previous
	switch verb {
	case "baseline-publish":
		return before.Draft && !after.Draft && after.Version == "V1" && after.PublishedGeneration > before.PublishedGeneration &&
			(before.PublishedRevision == 0 && after.PublishedRevision <= 1 ||
				before.PublishedRevision != 0 && after.PublishedRevision == before.PublishedRevision+1 && after.PublishedReleaseID != before.PublishedReleaseID)
	case "baseline-rollback":
		return samePublished && after.Version == before.Previous && after.Previous == before.Version && after.Draft == before.Draft
	case "baseline-start":
		return samePublished && sameSelection && after.Draft == before.Draft
	default:
		return samePublished && sameSelection
	}
}

func validateImageOperation(verb string, before factorynative.VersionResult) error {
	switch verb {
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
	}
	return nil
}

func versionBoots(verb string) bool {
	return verb == "baseline-start" || verb == "baseline-update" || verb == "baseline-resume"
}

var versionBoot = regexp.MustCompile(`^[0-9A-F]{4}$`)
var versionRelease = regexp.MustCompile(`^[0-9a-f]{64}$`)

func decodeVersionReceipt(data []byte, system, verb string) (factorynative.VersionResult, error) {
	var empty factorynative.VersionResult
	invalid := errors.New("出厂桌面 helper 未返回有效的两槽位回执；未请求重启，请联系管理员核对 BootNext 和配套 helper")
	verification := "sealed-metadata"
	switch verb {
	case "baseline-status":
		verification = "authenticated-catalog"
	case "baseline-publish":
		verification = "offline-chain"
	case "baseline-start", "baseline-update", "baseline-resume", "baseline-discard", "baseline-rollback":
	default:
		return empty, invalid
	}
	var fields map[string]json.RawMessage
	if len(data) > 4096 || !utf8.Valid(data) || nativegate.StrictJSON(data, &fields) != nil {
		return empty, invalid
	}
	keys := []string{"schemaVersion", "systemId", "action", "version", "draft", "previous", "publishedGeneration", "verification"}
	_, hasRevision := fields["publishedRevision"]
	_, hasRelease := fields["publishedReleaseId"]
	if hasRevision != hasRelease {
		return empty, invalid
	}
	if hasRelease {
		keys = append(keys, "publishedRevision", "publishedReleaseId")
	}
	boots := versionBoots(verb)
	if boots {
		keys = append(keys, "bootSlot", "bootNext")
	}
	if _, ok := fields["maintenanceWarning"]; ok && (boots || verb == "baseline-publish") {
		keys = append(keys, "maintenanceWarning")
	}
	if len(fields) != len(keys) {
		return empty, invalid
	}
	for _, key := range keys {
		if value, ok := fields[key]; !ok || bytes.Equal(value, []byte("null")) {
			return empty, invalid
		}
	}
	var result factorynative.VersionResult
	if json.Unmarshal(data, &result) != nil || result.SchemaVersion != factorynative.VersionReceiptSchema || result.SystemID != system || result.Action != verb ||
		result.Verification != verification || boots && !versionBoot.MatchString(result.BootNext) {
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
	case "baseline-publish", "baseline-discard":
		if result.Draft || verb == "baseline-publish" && result.Version != "V1" {
			return empty, invalid
		}
	}
	if boots {
		want := result.Version
		if verb != "baseline-start" {
			want = "V0"
			if result.PublishedGeneration != 0 {
				want = "V1"
			}
		}
		if result.BootSlot != want {
			return empty, invalid
		}
	}
	return result, nil
}
