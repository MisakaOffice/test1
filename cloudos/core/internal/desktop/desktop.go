package desktop

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type Device interface {
	Check(context.Context) error
	CheckOffline(context.Context) error
	Capture(context.Context, *os.File, func(done, total int64)) error
	Restore(context.Context, *os.File, string) error
	Schedule(context.Context) error
}

type restoreProgressDevice interface {
	RestoreWithProgress(context.Context, *os.File, string, func(string, int64, int64)) error
}

type Controller struct {
	Directory, SystemID, Binding string
	Generation                   string
	Device                       Device
	Reboot                       func(context.Context) error
	Progress                     Progress
}

type Progress func(phase string, done, total int64)

func (progress Progress) forPhase(phase string) func(done, total int64) {
	if progress == nil {
		return nil
	}
	return func(done, total int64) { progress(phase, done, total) }
}

type Request struct{ Action, Mode, Snapshot, Name, Operation string }

type Snapshot struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	CreatedAt string `json:"createdAt"`
}

type FactoryBaseline struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type ImageUpdates struct {
	LineageID             string          `json:"lineageId,omitempty"`
	V0SHA256              string          `json:"v0Sha256,omitempty"`
	ContentSHA256         string          `json:"contentSha256,omitempty"`
	UpdateWorkflowNoGrant bool            `json:"updateWorkflowNoGrant,omitempty"`
	DebugNoGrant          bool            `json:"debugNoGrant,omitempty"`
	Version               string          `json:"version"`
	Draft                 bool            `json:"draft"`
	Persistent            bool            `json:"persistent,omitempty"`
	Previous              string          `json:"previous"`
	PublishedRevision     uint64          `json:"publishedRevision,omitempty"`
	PublishedReleaseID    string          `json:"publishedReleaseId,omitempty"`
	Storage               *StorageSummary `json:"storage,omitempty"`
	StorageWarning        string          `json:"storageWarning,omitempty"`
	Reclaimed             *ReclaimReport  `json:"reclaimed,omitempty"`
	CompactedBytes        uint64          `json:"compactedBytes,omitempty"`
}

// StorageSummary mirrors the WINCACHE usage block reported by baseline-status.
type StorageSummary struct {
	CacheTotalBytes          uint64 `json:"cacheTotalBytes"`
	CacheFreeBytes           uint64 `json:"cacheFreeBytes"`
	BaseBytes                uint64 `json:"baseBytes"`
	ActiveBytes              uint64 `json:"activeBytes"`
	PublishedBytes           uint64 `json:"publishedBytes"`
	ReclaimableBytes         uint64 `json:"reclaimableBytes"`
	OrphanBytes              uint64 `json:"orphanBytes"`
	BaseDynamic              bool   `json:"baseDynamic"`
	BaseVirtualBytes         uint64 `json:"baseVirtualBytes"`
	BaseCompactEstimateBytes uint64 `json:"baseCompactEstimateBytes,omitempty"`
}

func (summary StorageSummary) valid() bool {
	const limit = 1 << 60
	for _, value := range []uint64{summary.CacheTotalBytes, summary.CacheFreeBytes, summary.BaseBytes, summary.ActiveBytes,
		summary.PublishedBytes, summary.ReclaimableBytes, summary.OrphanBytes, summary.BaseVirtualBytes, summary.BaseCompactEstimateBytes} {
		if value > limit {
			return false
		}
	}
	if summary.BaseDynamic && summary.BaseCompactEstimateBytes != 0 {
		return false
	}
	return summary.CacheFreeBytes <= summary.CacheTotalBytes && summary.BaseCompactEstimateBytes <= summary.BaseBytes
}

// ReclaimReport describes what baseline-reclaim-orphans deleted or left alone.
type ReclaimReport struct {
	Files   []string `json:"files"`
	Bytes   uint64   `json:"bytes"`
	Skipped []string `json:"skipped"`
}

type Reply struct {
	SystemID        string           `json:"systemId"`
	Mode            string           `json:"mode"`
	Baseline        string           `json:"baseline"`
	Snapshots       []Snapshot       `json:"snapshots"`
	Ready           bool             `json:"ready"`
	CanSnapshot     bool             `json:"canSnapshot"`
	Reason          string           `json:"reason,omitempty"`
	FactoryBaseline *FactoryBaseline `json:"factoryBaseline,omitempty"`
	ImageUpdates    *ImageUpdates    `json:"imageUpdates,omitempty"`
	Repair          *RepairState     `json:"repair,omitempty"`
}

type RepairState struct {
	Phase   string `json:"phase"`
	Message string `json:"message,omitempty"`
}

var snapshotID = regexp.MustCompile(`^s-[A-Z2-7]{26}$`)

func ValidName(name string) bool {
	return utf8.ValidString(name) && strings.TrimSpace(name) == name && name != "" && utf8.RuneCountInString(name) <= 64 && strings.IndexFunc(name, unicode.IsControl) < 0
}

func (req Request) Valid() bool {
	if req.Action == "desktop-image" {
		return req.Mode == "" && req.Name == "" && req.Snapshot == "" && imageHelperVerb(req.Operation) != ""
	}
	if req.Operation != "" {
		return false
	}
	switch req.Action {
	case "desktop-status", "desktop-start":
		return req.Mode == "" && req.Name == "" && req.Snapshot == ""
	case "desktop-mode":
		return req.Name == "" && (req.Mode == "keep" && req.Snapshot == "" ||
			req.Mode == "restore" && (req.Snapshot == FactoryBaselineID || snapshotID.MatchString(req.Snapshot)))
	case "desktop-create":
		return req.Mode == "" && req.Snapshot == "" && ValidName(req.Name)
	case "desktop-rollback":
		return req.Mode == "" && req.Name == "" && snapshotID.MatchString(req.Snapshot)
	default:
		return false
	}
}

func NotReady(systemID string, err error) Reply {
	return Reply{SystemID: systemID, Mode: "keep", Snapshots: []Snapshot{}, Reason: err.Error()}
}

func (ctl Controller) InitialStatus(ctx context.Context) Reply {
	state := catalog{SystemID: ctl.SystemID, Mode: "keep"}
	if err := ctl.Device.Check(ctx); err != nil {
		return NotReady(ctl.SystemID, err)
	}
	return ctl.readiness(ctx, state)
}

func (ctl Controller) Do(ctx context.Context, req Request) (Reply, error) {
	if !req.Valid() || req.Action == "desktop-image" || req.Snapshot == FactoryBaselineID || ctl.Device == nil || ctl.Reboot == nil || ctl.SystemID == "" || ctl.Binding == "" {
		return Reply{}, errors.New("无效的桌面请求或登记")
	}
	if err := ctx.Err(); err != nil {
		return Reply{}, err
	}
	store, err := openStore(ctl.Directory, ctl.SystemID, ctl.Binding)
	if err != nil {
		return Reply{}, err
	}
	defer store.root.Close()
	state, err := store.load()
	if err != nil {
		return Reply{}, err
	}
	reply := state.reply()
	if err := ctl.Device.Check(ctx); err != nil {
		if req.Action == "desktop-status" {
			reply.Reason = err.Error()
			return reply, nil
		}
		return Reply{}, err
	}
	if req.Action == "desktop-status" {
		return ctl.readiness(ctx, state), nil
	}
	if state.Pending != "" && !(req.Action == "desktop-rollback" && state.Pending == req.Snapshot) {
		return Reply{}, errors.New("上次回滚未确认完成。请在快照管理中重新回滚到同一快照；当前禁止启动")
	}
	switch req.Action {
	case "desktop-create":
		if len(state.Entries) >= 256 {
			return Reply{}, errors.New("本系统已达到 256 个快照上限")
		}
		for _, entry := range state.Entries {
			if strings.EqualFold(entry.Name, req.Name) {
				return Reply{}, errors.New("快照名称已存在")
			}
		}
		if err = ctl.Device.CheckOffline(ctx); err != nil {
			return Reply{}, err
		}
		point := Snapshot{ID: "s-" + rand.Text(), Name: req.Name, CreatedAt: time.Now().UTC().Format(time.RFC3339Nano)}
		if err = store.capture(ctx, &state, point, ctl.Generation, ctl.Device.Capture, ctl.Progress); err != nil {
			return Reply{}, err
		}
	case "desktop-mode":
		if req.Mode == "restore" {
			point, err := state.find(req.Snapshot)
			if err != nil {
				return Reply{}, err
			}
			if err = ctl.matchVersion(point); err != nil {
				return Reply{}, err
			}
			if err = ctl.Device.CheckOffline(ctx); err != nil {
				return Reply{}, err
			}
			file, err := store.openPoint(ctx, point, false, nil)
			if err != nil {
				return Reply{}, err
			}
			file.Close()
			state.Baseline = req.Snapshot
		}
		state.Mode = req.Mode
		if err = store.save(state); err != nil {
			return Reply{}, err
		}
	case "desktop-rollback":
		if err = ctl.restore(ctx, store, &state, req.Snapshot); err != nil {
			return Reply{}, err
		}
	case "desktop-start":
		restored := state.Mode == "restore"
		if restored {
			if err = ctl.restore(ctx, store, &state, state.Baseline); err != nil {
				return Reply{}, err
			}
			if ctl.Progress != nil {
				ctl.Progress("boot", 0, 1)
			}
		}
		if err = ctl.Device.Schedule(ctx); err != nil {
			return Reply{}, err
		}
		if err = ctl.Reboot(ctx); err != nil {
			return Reply{}, fmt.Errorf("Windows 已选为下次启动项，但重启失败；请勿重复点击，先检查电源操作：%w", err)
		}
		if restored && ctl.Progress != nil {
			ctl.Progress("boot", 1, 1)
		}
		reply.Ready = true
		return reply, nil
	}
	return ctl.readiness(ctx, state), nil
}

func (ctl Controller) readiness(ctx context.Context, state catalog) Reply {
	reply := state.reply()
	if state.Pending != "" {
		entry, _ := state.find(state.Pending)
		reply.Reason = fmt.Sprintf("上次回滚未完成，请在快照管理中重试「%s」。", entry.Name)
		return reply
	}
	err := ctl.Device.CheckOffline(ctx)
	reply.CanSnapshot = err == nil
	reply.Ready = state.Mode == "keep" || err == nil
	if state.Mode == "restore" {
		point, _ := state.find(state.Baseline)
		if problem := ctl.matchVersion(point); problem != nil {
			reply.Ready = false
			reply.Reason = problem.Error()
			return reply
		}
	}
	if err != nil {
		reply.Reason = err.Error()
	}
	return reply
}

func (ctl Controller) restore(ctx context.Context, store *storage, state *catalog, id string) error {
	point, err := state.find(id)
	if err != nil {
		return err
	}
	if err = ctl.matchVersion(point); err != nil {
		return err
	}
	if err = ctl.Device.CheckOffline(ctx); err != nil {
		return err
	}
	file, err := store.openPoint(ctx, point, true, ctl.Progress.forPhase("checksum"))
	if err != nil {
		return err
	}
	defer file.Close()
	if state.Pending == "" {
		state.Pending = id
		if err = store.save(*state); err != nil {
			return err
		}
	}
	var completedReadback int64
	if device, ok := ctl.Device.(restoreProgressDevice); ok && ctl.Progress != nil {
		err = device.RestoreWithProgress(ctx, file, point.SHA256, func(phase string, done, total int64) {
			if phase == "readback" && done == total {
				completedReadback = total
				return
			}
			ctl.Progress(phase, done, total)
		})
	} else {
		err = ctl.Device.Restore(ctx, file, point.SHA256)
	}
	if err != nil {
		return fmt.Errorf("未完成回滚，已禁止启动；请重试「%s」：%w", point.Name, err)
	}
	state.Pending = ""
	state.Baseline = id
	if err = store.save(*state); err != nil {
		return err
	}
	if completedReadback > 0 {
		ctl.Progress("readback", completedReadback, completedReadback)
	}
	return nil
}

func (ctl Controller) matchVersion(point storedPoint) error {
	if point.Generation != ctl.Generation {
		return errors.New("此快照属于另一个系统还原点，未改动当前 C:。请选择当前版本的快照。")
	}
	return nil
}
