package manager

import (
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"clouddesktop/shared/fleet"
)

const busyQuery = `SELECT EXISTS(SELECT 1 FROM task WHERE target=? AND kind IN ('boot_system','enter_cloudos','shutdown','reboot','lan_sender','lan_receiver') AND (status IN ('queued','running','waiting_guest','waiting_cloudos','uncertain') OR (status='scheduled' AND updated+json_extract(payload,'$.delay_seconds')*1000+20000>?)))`

func lanPayload(item fleet.System) fleet.Payload {
	return fleet.Payload{Alias: item.Alias, InstanceID: item.ID, Mode: item.Mode, Revision: item.Revision, LineageID: item.LineageID, V0SHA256: item.V0SHA256, ContentSHA256: item.ContentSHA256}
}

type lanCandidate struct {
	device  deviceState
	image   fleet.System
	row     fleet.LANRow
	lastJob int64
}

func inspectCandidate(tx *sql.Tx, device deviceState, source fleet.System, role string) (lanCandidate, error) {
	diff := fleet.CompareImage(source, device.Terminal)
	candidate := lanCandidate{device: device, image: diff.Target, row: fleet.LANRow{ID: device.ID, Role: role, State: "blocked"}}
	var busy bool
	if err := tx.QueryRow(busyQuery, device.ID, stamp()).Scan(&busy); err != nil {
		return candidate, err
	}
	if err := tx.QueryRow(`SELECT COALESCE(MAX(id),0) FROM task WHERE target=?`, device.ID).Scan(&candidate.lastJob); err != nil {
		return candidate, err
	}
	switch {
	case !device.Online || device.InstanceID != "cloudos" || device.boot == "":
		candidate.row.Reason = "先让已绑定的 CloudOS 上线"
	case !slices.Contains(device.Capabilities, "lan_prepare"):
		candidate.row.Reason = "本机尚未允许同传准备，或同传正在运行"
	case busy:
		candidate.row.Reason = "有未完成或待核对的操作"
	case role == "sender" && (diff.State != "current" || diff.Target.ID != source.ID):
		candidate.row.Reason = diff.Reason
	case role == "receiver" && diff.State != "incremental":
		candidate.row.Reason = diff.Reason
	case !diff.Target.LANEligible:
		candidate.row.Reason = "此实例不支持远程准备同传，请在本机核对"
	case diff.Target.Mode != "restore" && diff.Target.Mode != "persist":
		candidate.row.Reason = "无法核实当前模式"
	default:
		candidate.row.State = "ready"
		candidate.row.Reason = "仅进入同传模式，邀请和接收仍需在本机确认"
	}
	return candidate, nil
}

func (srv *server) lan(req *http.Request, actor string) (any, error) {
	var input fleet.LANRequest
	if decode(req, &input) != nil || input.SourceID <= 0 || !validInstance(input.InstanceID) || len(input.IDs) == 0 || len(input.IDs) > 128 {
		return nil, invalid
	}
	now := time.Now().Unix()
	expires := now + 120
	if actor != "" {
		raw, _, ok := strings.Cut(input.Digest, ".")
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if !ok || err != nil || parsed <= now || parsed > expires {
			return nil, rejection{409, "同传预检缺失或已过期，请刷新"}
		}
		expires = parsed
	}
	tx, err := srv.db.BeginTx(req.Context(), nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err = expire(tx, 0); err != nil {
		return nil, err
	}
	plan := fleet.LANPlan{}
	candidates := make([]lanCandidate, 0, len(input.IDs)+1)
	seen := map[int64]bool{}
	signature := hmac.New(sha256.New, []byte(srv.config.AdminToken))
	fmt.Fprintln(signature, expires)
	ready := 0
	for _, id := range append([]int64{input.SourceID}, input.IDs...) {
		if id <= 0 || seen[id] {
			return nil, invalid
		}
		seen[id] = true
		device, err := loadDevice(tx, id)
		if err != nil {
			return nil, err
		}
		role := "receiver"
		if id == input.SourceID {
			role = "sender"
			for _, item := range device.Systems {
				if item.ID == input.InstanceID {
					plan.Source = item
					break
				}
			}
			if plan.Source.ID == "" {
				return nil, rejection{409, "找不到所选源映像"}
			}
		}
		candidate, err := inspectCandidate(tx, device, plan.Source, role)
		if err != nil {
			return nil, err
		}
		if candidate.row.State == "ready" && role == "receiver" {
			ready++
		}
		candidates = append(candidates, candidate)
		plan.Rows = append(plan.Rows, candidate.row)
		fmt.Fprintln(signature, marshal([]any{candidate.row, candidate.image, device.boot, candidate.lastJob}))
	}
	plan.Digest = fmt.Sprintf("%d.%s", expires, hex.EncodeToString(signature.Sum(nil)))
	if actor == "" {
		return plan, nil
	}
	if !matches(input.Digest, plan.Digest) || plan.Rows[0].State != "ready" || ready == 0 {
		return nil, rejection{409, "同传条件已变化或没有可用收发端，请重新预检"}
	}
	plan.Batch = secret()[:16]
	for _, candidate := range candidates {
		if candidate.row.State != "ready" {
			continue
		}
		cmd := fleet.Command{Type: "lan_" + candidate.row.Role, Payload: lanPayload(candidate.image)}
		job, err := enqueue(tx, candidate.device, cmd, plan.Batch)
		if err != nil {
			return nil, err
		}
		if err = record(tx, actor, cmd.Type, fmt.Sprintf("batch:%s device:%d #%d", plan.Batch, candidate.device.ID, job)); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	for _, candidate := range candidates {
		if candidate.row.State == "ready" {
			srv.wakeTasks(candidate.device.ID)
		}
	}
	return plan, nil
}
