package manager

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"clouddesktop/shared/fleet"
)

type endpoint struct {
	device                     int64
	instance, os, boot, active string
}

var instancePattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)

func validInstance(id string) bool {
	return instancePattern.MatchString(id) && id != "." && id != ".." && !strings.EqualFold(id, "cloudos") && !strings.EqualFold(id, "legacy")
}
func guestOS(os string) bool { return os == "windows" || os == "linux" }

func (srv *server) pair(req *http.Request, actor string) (any, error) {
	var input fleet.PairRequest
	revoke := req.URL.Path == "/api/manage/revoke"
	if decode(req, &input) != nil || input.ID <= 0 || !(input.OS == "cloudos" && input.InstanceID == "cloudos" || guestOS(input.OS) && validInstance(input.InstanceID) || revoke && input.InstanceID == "legacy" && input.OS == "guest") {
		return nil, invalid
	}
	tx, err := srv.db.BeginTx(req.Context(), nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var active, raw string
	if err = tx.QueryRow(`SELECT instance,systems FROM active WHERE device=?`, input.ID).Scan(&active, &raw); err != nil {
		return nil, err
	}
	var result any
	action := "pair"
	if revoke {
		action = "revoke"
		if active == input.InstanceID {
			if _, err = tx.Exec(`DELETE FROM boot_history WHERE device=? AND instance=? AND boot=(SELECT boot FROM binding WHERE device=? AND instance=?)`, input.ID, input.InstanceID, input.ID, input.InstanceID); err != nil {
				return nil, err
			}
		}
		var count int64
		for _, query := range []string{`DELETE FROM binding WHERE device=? AND instance=? AND os=?`, `DELETE FROM pairing WHERE device=? AND instance=? AND os=?`} {
			res, err := tx.Exec(query, input.ID, input.InstanceID, input.OS)
			if err != nil {
				return nil, err
			}
			removed, _ := res.RowsAffected()
			count += removed
		}
		if count == 0 {
			return nil, missing
		}
		if active == input.InstanceID {
			if _, err = tx.Exec(`UPDATE terminal SET seen=0 WHERE id=?`, input.ID); err != nil {
				return nil, err
			}
		}
		if input.OS == "cloudos" {
			if _, err = tx.Exec(`UPDATE active SET systems='null' WHERE device=?`, input.ID); err != nil {
				return nil, err
			}
			if _, err = tx.Exec(`DELETE FROM pairing WHERE device=?`, input.ID); err != nil {
				return nil, err
			}
		}
		_, err = tx.Exec(`UPDATE task SET status=CASE WHEN status='queued' THEN 'cancelled' ELSE 'uncertain' END,message='实例绑定已撤销，请核对已下发的操作',updated=? WHERE target=? AND status IN ('queued','running','waiting_cloudos','waiting_guest','opened') AND (id IN (SELECT job FROM route WHERE owner=?) OR json_extract(payload,'$.instance_id')=? OR (?='cloudos' AND kind IN ('boot_system','enter_cloudos')))`, stamp(), input.ID, input.InstanceID, input.InstanceID, input.InstanceID)
	} else {
		var exists bool
		if err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM binding WHERE device=? AND instance=?)`, input.ID, input.InstanceID).Scan(&exists); err != nil {
			return nil, err
		}
		if exists {
			return nil, rejection{409, "instance already bound"}
		}
		if guestOS(input.OS) {
			var systems []fleet.System
			if err = json.Unmarshal([]byte(raw), &systems); err != nil {
				return nil, err
			}
			if !slices.ContainsFunc(systems, func(item fleet.System) bool { return item.ID == input.InstanceID && item.OS == input.OS }) {
				return nil, rejection{409, "instance not in CloudOS inventory"}
			}
		}
		code := fleet.PairCode{Code: secret(), ExpiresAt: time.Now().Add(10 * time.Minute).UTC()}
		_, err = tx.Exec(`INSERT OR REPLACE INTO pairing(device,instance,os,code,expires) VALUES(?,?,?,?,?)`, input.ID, input.InstanceID, input.OS, hash(code.Code), code.ExpiresAt.UnixMilli())
		result = code
	}
	if err != nil {
		return nil, err
	}
	if err = record(tx, actor, action, fmt.Sprintf("device:%d %s %s", input.ID, input.OS, input.InstanceID)); err != nil {
		return nil, err
	}
	return result, tx.Commit()
}

type beat struct {
	LANStatus    string `json:"lan_status"`
	Status, IP   string
	OS           string          `json:"current_system"`
	Instance     string          `json:"instance_id"`
	Boot         string          `json:"boot_id"`
	Capabilities []string        `json:"capabilities"`
	Systems      []fleet.System  `json:"systems"`
	Inventory    fleet.Inventory `json:"inventory"`
	Metrics      fleet.Metrics   `json:"metrics"`
	Handoff      string          `json:"handoff"`
}

func (current endpoint) heartbeat(tx *sql.Tx, req *http.Request) (any, error) {
	var input beat
	if decode(req, &input) != nil || len(input.Capabilities) > 32 || len(input.Systems) > 128 || !clean(input.Boot, 128) || len(input.Handoff) > 64 || !clean(input.LANStatus, 256) || current.os != "cloudos" && input.LANStatus != "" {
		return nil, invalid
	}
	for _, capability := range input.Capabilities {
		if !clean(capability, 64) {
			return nil, invalid
		}
	}
	if current.instance == "legacy" {
		if input.Instance != "" || !guestOS(input.OS) || current.active != "legacy" {
			return nil, invalid
		}
	} else if input.Instance != current.instance || input.OS != current.os || strings.TrimSpace(input.Boot) == "" {
		return nil, invalid
	}
	if current.os == "cloudos" {
		if input.Status != "online_cloudos" || input.Handoff != "" {
			return nil, invalid
		}
		seen := map[string]bool{}
		for _, item := range input.Systems {
			if !clean(item.LineageID, 256) || !clean(item.BlockedReason, 1024) || item.V0SHA256 != "" && !fleet.ValidDigest(item.V0SHA256) || item.ContentSHA256 != "" && !fleet.ValidDigest(item.ContentSHA256) {
				return nil, invalid
			}
			if !validInstance(item.ID) || seen[item.ID] || !guestOS(item.OS) || !clean(item.Name, 256) || !clean(item.Alias, 128) || !clean(item.Revision, 256) || !clean(item.Mode, 64) {
				return nil, invalid
			}
			seen[item.ID] = true
		}
	} else if input.Status != "online_guest" || len(input.Systems) != 0 {
		return nil, invalid
	}
	if current.active != current.instance || current.boot != input.Boot {
		res, err := tx.Exec(`INSERT OR IGNORE INTO boot_history VALUES(?,?,?)`, current.device, current.instance, input.Boot)
		if err != nil {
			return nil, err
		}
		if count, _ := res.RowsAffected(); count != 1 {
			return nil, rejection{409, "stale boot session"}
		}
		if _, err = tx.Exec(`UPDATE task SET status='blocked',message='原启动会话已结束',updated=? WHERE target=? AND status='queued'`, stamp(), current.device); err != nil {
			return nil, err
		}
		if current.active == current.instance && current.boot != "" && current.instance != "legacy" {
			var job int64
			err = tx.QueryRow(`SELECT t.id FROM task t JOIN route r ON r.job=t.id
				WHERE t.target=? AND t.kind='reboot' AND t.status='scheduled' AND r.owner=? AND r.boot=?
				AND t.updated+json_extract(t.payload,'$.delay_seconds')*1000+?>=? ORDER BY t.id DESC LIMIT 1`, current.device, current.instance, current.boot, taskTTL, stamp()).Scan(&job)
			if err == nil {
				err = finish(tx, job, "verified", "已核实重启后新会话上线")
			}
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return nil, err
			}
		}
	}
	if _, err := tx.Exec(`UPDATE binding SET boot=?,caps=? WHERE device=? AND instance=?`, input.Boot, marshal(input.Capabilities), current.device, current.instance); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`UPDATE active SET instance=?,systems=CASE WHEN ?='cloudos' THEN ? ELSE systems END WHERE device=?`, current.instance, current.os, marshal(input.Systems), current.device); err != nil {
		return nil, err
	}
	if current.os == "cloudos" && input.Systems != nil {
		if _, err := tx.Exec(`DELETE FROM pairing WHERE device=? AND os IN ('windows','linux') AND NOT EXISTS (
			SELECT 1 FROM active,json_each(active.systems) AS item WHERE active.device=pairing.device
			AND item.value->>'id'=pairing.instance AND item.value->>'os'=pairing.os)`, current.device); err != nil {
			return nil, err
		}
	}
	input.Inventory.OS = input.OS
	if input.IP != "" {
		input.Inventory.IP = input.IP
	}
	var name, group string
	if err := tx.QueryRow(`UPDATE terminal SET seen=?,inventory=json_set(?, '$.mac',mac,'$.lan_status',?),metrics=? WHERE id=? RETURNING name,team`, stamp(), marshal(input.Inventory), input.LANStatus, marshal(input.Metrics), current.device).Scan(&name, &group); err != nil {
		return nil, err
	}
	challenge, err := current.advance(tx, input)
	if err != nil {
		return nil, err
	}
	return map[string]any{"terminal_id": current.device, "name": name, "group": group, "handoff": challenge, "task_wait": current.instance != "legacy"}, nil
}
