package cloudfleet

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"clouddesktop/cloudos/core/internal/nativegate"
	"clouddesktop/shared/fleet"
)

type fleetExecutor func(context.Context, []string, []byte) ([]byte, error)

var (
	ErrBootUncertain  = errors.New("启动提交状态不明，请在本机核对，不要重复提交")
	errNotSubmitted   = errors.New("本机运行时确认未提交启动")
	executorDesktopID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	executorPoolID    = regexp.MustCompile(`^[a-f0-9]{32}$`)
	executorDeviceID  = regexp.MustCompile(`(?i)^(CON|PRN|AUX|NUL|COM[0-9]|LPT[0-9])(\.|$)`)
	executorBootLock  sync.Mutex
)

func Inventory(ctx context.Context) ([]fleet.System, error) {
	return fleetExecutor(runFleetRuntime).inventory(ctx)
}

func Boot(ctx context.Context, target fleet.Payload) error {
	if !executorBootLock.TryLock() {
		return errors.New("已有启动请求正在处理")
	}
	defer executorBootLock.Unlock()
	return fleetExecutor(runFleetRuntime).boot(ctx, target)
}

func runFleetRuntime(ctx context.Context, args []string, input []byte) ([]byte, error) {
	return fleetRuntimeCommand(ctx, args, input).Output()
}

func fleetRuntimeCommand(ctx context.Context, args []string, input []byte) *exec.Cmd {
	command := exec.CommandContext(ctx, "/usr/local/libexec/cloudos-runtime", args...)
	command.Dir = "/"
	command.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	if len(args) > 0 && args[0] == "desktop-status" {
		command.Env = append(command.Env, "CLOUDOS_FLEET_INVENTORY=1")
	}
	command.Stdin = bytes.NewReader(input)
	command.WaitDelay = time.Second
	return command
}

func executorValidID(id string) bool {
	return executorDesktopID.MatchString(id) && !strings.HasSuffix(id, ".") && !executorDeviceID.MatchString(id) &&
		!strings.EqualFold(id, "cloudos") && !strings.EqualFold(id, "legacy")
}

func (run fleetExecutor) call(ctx context.Context, operation, id, mode string, result any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var args []string
	var input []byte
	switch operation {
	case "discover":
		args = []string{"discover"}
	case "desktop-status", "desktop-start":
		if !executorValidID(id) {
			return errors.New("无效的本机桌面标识")
		}
		args = []string{operation, "--system-id", id}
	case "status", "pool-inventory", "pool-list", "pool-inspect", "pool-p3-layers", "pool-p3-check", "pool-p3-start", "pool-win-check", "pool-win-start":
		args = []string{"maintenance", operation}
		fields := map[string]string{}
		if operation != "status" && operation != "pool-inventory" && operation != "pool-list" {
			if !executorPoolID.MatchString(id) || strings.Trim(id, "0") == "" {
				return errors.New("无效的实例标识")
			}
			fields["instanceId"] = id
		}
		if operation == "pool-p3-check" || operation == "pool-p3-start" {
			fields["source"] = "linux-p3"
		}
		if strings.HasSuffix(operation, "-start") {
			if mode != "restore" && mode != "persist" {
				return errors.New("无效的启动模式")
			}
			fields["mode"] = mode
		}
		input, _ = json.Marshal(fields)
	default:
		return errors.New("不支持的本机启动操作")
	}
	if !strings.HasSuffix(operation, "-start") {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
	}
	data, err := run(ctx, args, input)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var envelope struct {
		Protocol int
		OK       bool
		Command  string
		Result   json.RawMessage
		Error    *struct{ Code, Message string }
	}
	if len(data) > 2<<20 || nativegate.StrictJSON(data, &envelope) != nil || envelope.Protocol != 1 || envelope.Command != args[0] {
		return fmt.Errorf("%s: 本机运行时回执无效", operation)
	}
	if err != nil || !envelope.OK || envelope.Error != nil {
		if (operation == "pool-p3-start" || operation == "pool-win-start") && !envelope.OK && len(envelope.Result) == 0 && envelope.Error != nil && envelope.Error.Code == "p3-not-submitted" {
			if strings.Contains(envelope.Error.Message, "工作盘有改动或状态不明") {
				return fmt.Errorf("%w：Windows 工作盘存在未保存更改或状态不明，请先在本机处理", errNotSubmitted)
			}
			return errNotSubmitted
		}
		return fmt.Errorf("%s: 本机运行时拒绝操作或执行失败", operation)
	}
	if len(envelope.Result) == 0 || envelope.Result[0] != '{' || json.Unmarshal(envelope.Result, result) != nil {
		return fmt.Errorf("%s: 本机运行时结果无效", operation)
	}
	return nil
}

type executorEntry struct {
	fleet.System
	source, release, blocked string
}

type executorImage struct {
	LineageID     string `json:"lineageId"`
	V0SHA256      string `json:"v0Sha256"`
	ContentSHA256 string `json:"contentSha256"`
}

func (entry *executorEntry) setImage(image executorImage, slot string) {
	if image.LineageID != "" && !validText(image.LineageID, 256) || image.V0SHA256 != "" && !fleet.ValidDigest(image.V0SHA256) ||
		image.ContentSHA256 != "" && !fleet.ValidDigest(image.ContentSHA256) || slot == "V0" && image.V0SHA256 != "" && image.ContentSHA256 != "" && !strings.EqualFold(image.V0SHA256, image.ContentSHA256) {
		entry.blocked = "映像家族或内容指纹无效，请在本机核对"
		return
	}
	entry.LineageID, entry.V0SHA256, entry.ContentSHA256 = image.LineageID, image.V0SHA256, image.ContentSHA256
}

type executorDesktop struct {
	SystemID, Mode, Baseline, Reason string
	Ready                            bool
	Repair                           *struct{ Phase string }
	FactoryBaseline                  *struct{ ID string }
	ImageUpdates                     *struct {
		executorImage
		Version, Previous, PublishedReleaseID string
		PublishedRevision                     uint64
		Draft                                 *bool
		Persistent                            bool
	}
}

func (status executorDesktop) entry(id, name string) (executorEntry, error) {
	entry := executorEntry{System: fleet.System{ID: id, Name: name, Alias: name, OS: "windows"}, source: "desktop"}
	if status.SystemID != id || !status.Ready || status.FactoryBaseline == nil || status.FactoryBaseline.ID != "factory-baseline" {
		return entry, errors.New("无法确认工厂桌面身份或就绪状态")
	}
	switch status.Mode {
	case "keep":
		entry.Mode = "persist"
	case "restore":
		if status.Baseline != status.FactoryBaseline.ID {
			return entry, errors.New("工厂桌面缺少有效还原点")
		}
		entry.Mode = "restore"
	default:
		return entry, errors.New("未知的工厂桌面策略")
	}
	if image := status.ImageUpdates; image != nil {
		if image.Draft == nil || image.Version != "V0" && image.Version != "V1" {
			return entry, errors.New("无法核实工厂桌面映像修订")
		}
		if image.PublishedRevision != 0 && image.PublishedReleaseID != "" {
			entry.Revision = fmt.Sprintf("%s r%d", image.Version, image.PublishedRevision)
		} else if image.Version == "V0" && image.Previous == "" && image.PublishedRevision == 0 && image.PublishedReleaseID == "" {
			entry.Revision = "V0"
		}
		entry.release = image.PublishedReleaseID
		entry.setImage(image.executorImage, image.Version)
		if status.Mode == "keep" && !image.Persistent {
			entry.blocked = "未确认独立持久工作盘，为避免误用旧版更新草稿，请先在本机启动一次"
		}
		if image.Persistent && status.Mode != "keep" {
			entry.blocked = "持久工作盘与启动模式不一致"
		}
		if *image.Draft {
			entry.blocked = "工厂桌面有未保存的映像草稿"
		}
	}
	if entry.Revision == "" && entry.blocked == "" {
		entry.blocked = "本机未提供可核实的映像修订"
	}
	if status.Repair != nil || status.Reason != "" {
		entry.blocked = "工厂桌面存在修复任务或维护提示，请在本机确认"
	}
	return entry, nil
}

type executorInstance struct {
	InstanceID, Name, OSType, Source, Version, DefaultSlot string
	LineageID, V0SHA256, Activity, DefaultMode             string
	V1Revision                                             uint64
	Busy                                                   *bool
}

type executorLayers struct {
	executorImage
	InstanceID, DefaultMode, DefaultSlot, PersistentSlot  string
	HasPersistentLayer, HasV1, ConflictWithV1, DraftArmed *bool
	CurrentRevision, NextRevision                         *uint64
	Draft                                                 json.RawMessage
}

type executorDetail struct {
	executorInstance
	BootDeploymentReserved bool
	BootState              string
	Artifacts              []struct{ Role, SHA256 string }
}

func (run fleetExecutor) windowsDetails(ctx context.Context) (map[string]executorDetail, error) {
	var list struct {
		SchemaVersion    int
		Systems          []executorDetail
		PendingOperation json.RawMessage
	}
	if err := run.call(ctx, "pool-list", "", "", &list); err != nil {
		return nil, err
	}
	if list.SchemaVersion != 1 || list.Systems == nil || len(list.PendingOperation) != 0 {
		return nil, errors.New("实例详情无效或存在未完成事务")
	}
	details := make(map[string]executorDetail, len(list.Systems))
	for _, detail := range list.Systems {
		if _, exists := details[detail.InstanceID]; exists {
			return nil, errors.New("实例详情标识重复")
		}
		details[detail.InstanceID] = detail
	}
	return details, nil
}

func (detail executorDetail) verifyWindows(item executorInstance, entry *executorEntry, inspect bool) error {
	if detail.Busy == nil || *detail.Busy != *item.Busy {
		return errors.New("Windows 实例状态与目录不符")
	}
	detail.Busy = item.Busy
	if detail.executorInstance != item {
		return errors.New("Windows 实例详情与目录不符")
	}
	roles := map[string]string{}
	for _, artifact := range detail.Artifacts {
		if _, exists := roles[artifact.Role]; exists {
			return errors.New("Windows 实例的映像或引导文件角色重复")
		}
		roles[artifact.Role] = artifact.SHA256
	}
	root, hasRoot := roles["v0"]
	child, hasChild := roles["v1"]
	if !hasRoot || hasChild != (item.V1Revision > 0) || !strings.EqualFold(root, item.V0SHA256) {
		return errors.New("Windows 实例还原点与目录不符")
	}
	if root != "" || child != "" {
		if !fleet.ValidDigest(root) || hasChild && !fleet.ValidDigest(child) {
			return errors.New("Windows 实例还原点指纹无效")
		}
		selected := roles[strings.ToLower(item.DefaultSlot)]
		if entry.ContentSHA256 != "" && !strings.EqualFold(entry.ContentSHA256, selected) {
			return errors.New("Windows 实例当前还原点与清单指纹不符")
		}
		entry.ContentSHA256 = selected
	}
	if _, draft := roles["draft"]; draft {
		return errors.New("Windows 实例存在未保存草稿，请先在本机处理")
	}
	_, active := roles["active"]
	_, boot := roles["boot-config"]
	if !active || !boot || !detail.BootDeploymentReserved {
		return errors.New("Windows 实例的工作盘或独立引导尚未部署")
	}
	if detail.BootState != "firmware-registered" && (inspect || detail.BootState != "handoff-unverified") {
		return errors.New("Windows 实例的映像或引导状态未通过核验")
	}
	return nil
}

func (run fleetExecutor) poolEntry(ctx context.Context, item executorInstance, caps []string) (executorEntry, error) {
	entry := executorEntry{System: fleet.System{ID: item.InstanceID, Name: item.Name, Alias: item.Name, OS: item.OSType, Revision: item.Version}, release: item.LineageID}
	if !executorPoolID.MatchString(item.InstanceID) || strings.Trim(item.InstanceID, "0") == "" || item.Version == "" || item.Busy == nil || item.DefaultSlot != "V0" && item.DefaultSlot != "V1" {
		return entry, errors.New("导入实例标识、还原点或状态缺失")
	}
	switch {
	case item.OSType == "windows" && item.Source == "":
		entry.source, entry.Mode = "pool-win", item.DefaultMode
		if entry.Mode == "" {
			entry.Mode = "restore"
		} else if entry.Mode != "restore" && entry.Mode != "persist" {
			return entry, errors.New("Windows 实例默认启动模式无效")
		}
		image := executorImage{LineageID: item.LineageID, V0SHA256: item.V0SHA256}
		if item.DefaultSlot == "V0" {
			image.ContentSHA256 = item.V0SHA256
		}
		entry.setImage(image, item.DefaultSlot)
		if item.V1Revision == 0 && (item.Version != "V0" || item.DefaultSlot != "V0") || item.V1Revision > 0 && item.Version != fmt.Sprintf("V1 r%d", item.V1Revision) {
			return entry, errors.New("Windows 还原点与目录修订不符")
		}
		if item.DefaultSlot == "V0" && item.V1Revision > 0 {
			entry.Revision = fmt.Sprintf("V0 r%d", item.V1Revision)
		}
	case item.OSType == "linux" && item.Source == "linux-p3":
		entry.source = "pool-p3"
		if !slices.Contains(caps, "pool-p3-layers") {
			return entry, errors.New("缺少 Linux 工作层检查能力")
		}
		var layers executorLayers
		if err := run.call(ctx, "pool-p3-layers", item.InstanceID, "", &layers); err != nil {
			return entry, err
		}
		if layers.InstanceID != item.InstanceID || layers.DefaultSlot != strings.ToLower(item.DefaultSlot) ||
			layers.DefaultMode != "restore" && layers.DefaultMode != "persist" || layers.CurrentRevision == nil || layers.NextRevision == nil ||
			*layers.NextRevision != *layers.CurrentRevision+1 || item.Version != fmt.Sprintf("%s r%d", item.DefaultSlot, *layers.CurrentRevision) ||
			layers.HasV1 == nil || !*layers.HasV1 && item.DefaultSlot == "V1" || layers.HasPersistentLayer == nil || layers.ConflictWithV1 == nil || layers.DraftArmed == nil {
			return entry, errors.New("Linux 实例、工作层或修订信息不一致")
		}
		entry.Mode = layers.DefaultMode
		if !*layers.HasV1 {
			entry.Revision = "V0"
		}
		if layers.LineageID == "" {
			layers.LineageID = item.LineageID
		}
		if item.LineageID != "" && layers.LineageID != item.LineageID || item.V0SHA256 != "" && !strings.EqualFold(item.V0SHA256, layers.V0SHA256) {
			entry.blocked = "Linux 映像家族或根盘与目录不符"
		} else {
			entry.setImage(layers.executorImage, item.DefaultSlot)
		}
		switch {
		case *layers.ConflictWithV1:
			entry.blocked = "Linux 工作层与 V1 冲突"
		case len(layers.Draft) != 0 || *layers.DraftArmed:
			entry.blocked = "Linux 存在未保存草稿或待消费的草稿启动标记"
		case *layers.HasPersistentLayer || layers.PersistentSlot != "":
			entry.blocked = "Linux 存在未合并的工作层，请先在本机处理"
		}
	default:
		return entry, errors.New("导入实例的系统类型或来源不支持启动")
	}
	if !slices.Contains(caps, entry.source+"-check") || !slices.Contains(caps, entry.source+"-start") || entry.source == "pool-win" && !slices.Contains(caps, "pool-inspect") {
		entry.blocked = "缺少实例预检或启动能力"
	}
	return entry, nil
}

func (run fleetExecutor) scan(ctx context.Context, verifyID string) ([]executorEntry, error) {
	var status struct {
		Environment  string
		Capabilities []string
	}
	if err := run.call(ctx, "status", "", "", &status); err != nil {
		return nil, err
	}
	if status.Environment != "installed" || status.Capabilities == nil {
		return nil, errors.New("仅支持已安装且可核实能力的 CloudOS")
	}
	var discovery struct {
		Systems []struct {
			ID, Name string
			OS       string `json:"os_type"`
			Kind     string `json:"materialization_mode"`
		}
	}
	if err := run.call(ctx, "discover", "", "", &discovery); err != nil {
		return nil, err
	}
	var entries []executorEntry
	seen := map[string]bool{}
	for _, row := range discovery.Systems {
		if row.Kind != "factory-native" {
			seen[strings.ToLower(row.ID)] = true
			continue
		}
		if row.OS != "windows" || !executorValidID(row.ID) || len(discovery.Systems) != 1 {
			return nil, errors.New("工厂主桌面登记冲突")
		}
		var desktop executorDesktop
		if err := run.call(ctx, "desktop-status", row.ID, "", &desktop); err != nil {
			return nil, err
		}
		entry, err := desktop.entry(row.ID, row.Name)
		if err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	if slices.Contains(status.Capabilities, "pool-inventory") {
		var pool struct {
			SchemaVersion    int
			Systems          []executorInstance
			PendingOperation json.RawMessage
		}
		if err := run.call(ctx, "pool-inventory", "", "", &pool); err != nil {
			return nil, err
		}
		if pool.SchemaVersion != 1 || pool.Systems == nil || len(pool.PendingOperation) != 0 {
			return nil, errors.New("实例清单无效或存在未完成事务")
		}
		var details map[string]executorDetail
		for _, item := range pool.Systems {
			entry, err := run.poolEntry(ctx, item, status.Capabilities)
			if err != nil {
				return nil, err
			}
			if entry.source == "pool-win" && slices.Contains(status.Capabilities, "pool-list") {
				if details == nil {
					details, err = run.windowsDetails(ctx)
					if err != nil {
						return nil, err
					}
				}
				if err := details[item.InstanceID].verifyWindows(item, &entry, false); err != nil {
					entry.blocked = err.Error()
				}
			}
			if *item.Busy || item.Activity != "" {
				entry.blocked = "实例目录繁忙或有未完成的启动交接"
			}
			if entry.ID == verifyID && entry.source == "pool-win" && entry.blocked == "" {
				var detail executorDetail
				if err := run.call(ctx, "pool-inspect", item.InstanceID, "", &detail); err != nil {
					return nil, err
				}
				if err := detail.verifyWindows(item, &entry, true); err != nil {
					return nil, err
				}
			}
			entries = append(entries, entry)
		}
	} else if len(entries) == 0 {
		return nil, errors.New("无工厂主桌面且缺少实例清单能力")
	}
	for index, entry := range entries {
		entries[index].BlockedReason = entry.blocked
		key := strings.ToLower(entry.ID)
		if seen[key] || strings.TrimSpace(entry.Name) == "" || strings.ContainsFunc(entry.Name, unicode.IsControl) {
			return nil, errors.New("实例标识冲突或名称无效")
		}
		seen[key] = true
	}
	return entries, nil
}

func (run fleetExecutor) inventory(ctx context.Context) ([]fleet.System, error) {
	entries, err := run.scan(ctx, "")
	if err != nil {
		return nil, err
	}
	systems := make([]fleet.System, len(entries))
	for index, entry := range entries {
		systems[index] = entry.System
		systems[index].LANEligible = entry.source == "desktop" && entry.Mode == "restore" || entry.source == "pool-p3"
	}
	return systems, nil
}

func (run fleetExecutor) resolve(ctx context.Context, target fleet.Payload) (executorEntry, error) {
	entries, err := run.scan(ctx, target.InstanceID)
	if err != nil {
		return executorEntry{}, err
	}
	for _, entry := range entries {
		if entry.ID != target.InstanceID {
			continue
		}
		if entry.Revision == "" {
			return entry, errors.New("本机未提供可核实的映像修订")
		}
		if entry.Revision != target.Revision {
			return entry, errors.New("目标修订与本机不符")
		}
		if entry.blocked != "" {
			return entry, errors.New(entry.blocked)
		}
		if entry.Mode != target.Mode || !matchesImage(entry.System, target) {
			return entry, errors.New("目标启动模式或映像指纹与本机不符")
		}
		return entry, nil
	}
	return executorEntry{}, errors.New("未找到指定的本机系统实例")
}

func (run fleetExecutor) boot(ctx context.Context, target fleet.Payload) error {
	if !executorValidID(target.InstanceID) || target.Mode != "restore" && target.Mode != "persist" || target.Revision == "" || target.Message != "" || target.DelaySeconds != 0 {
		return errors.New("启动必须指定有效实例、修订和 restore 或 persist 模式")
	}
	entry, err := run.resolve(ctx, target)
	if err != nil {
		return err
	}
	var checked struct{ Source, InstanceID, Status, Mode, Slot, DefaultMode string }
	source := ""
	if entry.source == "pool-p3" {
		source = "linux-p3"
	}
	if entry.source != "desktop" {
		if err := run.call(ctx, entry.source+"-check", entry.ID, "", &checked); err != nil {
			return err
		}
		if checked.InstanceID != entry.ID || checked.Source != source || checked.Status != "checked" || checked.Slot != "" || checked.Mode != "" ||
			entry.source == "pool-win" && checked.DefaultMode != "" && checked.DefaultMode != entry.Mode {
			return errors.New("启动预检未通过、需要恢复或回执与实例不匹配")
		}
	}
	again, err := run.resolve(ctx, target)
	if err != nil {
		return err
	}
	if again != entry {
		return errors.New("预检期间目标发生变化，请刷新后重新确认")
	}
	if entry.source == "desktop" {
		var reply executorDesktop
		if err := run.call(ctx, "desktop-start", entry.ID, "", &reply); err != nil {
			return fmt.Errorf("%w：%w", ErrBootUncertain, err)
		}
		if reply.Repair != nil {
			return fmt.Errorf("%w：本机进入修复流程", ErrBootUncertain)
		}
		confirmed, err := reply.entry(entry.ID, entry.Name)
		if err != nil || confirmed.blocked != "" || confirmed.Mode != entry.Mode || confirmed.Revision != entry.Revision || confirmed.release != entry.release || reply.Reason != "" ||
			reply.ImageUpdates == nil || *reply.ImageUpdates.Draft {
			return ErrBootUncertain
		}
		return nil
	}
	var reply struct{ Source, InstanceID, Status, Mode, Slot string }
	if err := run.call(ctx, entry.source+"-start", entry.ID, target.Mode, &reply); err != nil {
		if errors.Is(err, errNotSubmitted) {
			return err
		}
		return fmt.Errorf("%w：%w", ErrBootUncertain, err)
	}
	if reply.InstanceID != entry.ID || reply.Source != source || reply.Status != "reboot-requested" || reply.Mode != target.Mode || reply.Slot != "" {
		return ErrBootUncertain
	}
	return nil
}
