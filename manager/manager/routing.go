package manager

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"clouddesktop/shared/fleet"
)

const deviceQuery = `SELECT t.id,t.name,t.team,t.seen,t.inventory,t.metrics,a.instance,a.systems,COALESCE(b.caps,'[]'),COALESCE(b.boot,''),COALESCE(json_extract(t.inventory,'$.lan_status'),''),
 (SELECT json_group_array(json_object('instance_id',instance,'os',os)) FROM binding WHERE device=t.id)
 FROM terminal t JOIN active a ON a.device=t.id LEFT JOIN binding b ON b.device=t.id AND b.instance=a.instance`

type deviceState struct {
	fleet.Terminal
	boot string
}

func (device *deviceState) scan(row interface{ Scan(...any) error }) error {
	var seen int64
	var inventory, metrics, systems, caps, bindings []byte
	if err := row.Scan(&device.ID, &device.Name, &device.Group, &seen, &inventory, &metrics, &device.InstanceID, &systems, &caps, &device.boot, &device.LANStatus, &bindings); err != nil {
		return err
	}
	if seen > 0 {
		device.LastSeen = time.UnixMilli(seen)
		device.Online = stamp()-seen < 20000
	}
	for _, field := range []struct {
		raw   []byte
		value any
	}{{inventory, &device.Inventory}, {metrics, &device.Metrics}, {systems, &device.Systems}, {caps, &device.Capabilities}, {bindings, &device.Bindings}} {
		if err := json.Unmarshal(field.raw, field.value); err != nil {
			return err
		}
	}
	return nil
}

func loadDevice(tx *sql.Tx, id int64) (deviceState, error) {
	var device deviceState
	err := device.scan(tx.QueryRow(deviceQuery+` WHERE t.id=?`, id))
	return device, err
}

func (device deviceState) resolve(payload *fleet.Payload) string {
	var target fleet.System
	for _, item := range device.Systems {
		if strings.EqualFold(item.Alias, payload.Alias) {
			if target.ID != "" {
				return "目标别名冲突"
			}
			target = item
		}
	}
	if target.ID == "" || target.Alias != payload.Alias {
		return "未找到指定别名"
	}
	if target.BlockedReason != "" {
		return target.BlockedReason
	}
	if !slices.Contains(device.Bindings, fleet.Binding{InstanceID: target.ID, OS: target.OS}) {
		return "目标 Guestool 未绑定"
	}
	if target.Mode != payload.Mode {
		return "还原模式不匹配，请先在本机处理"
	}
	if strings.TrimSpace(target.Revision) == "" || payload.InstanceID != "" && (target.ID != payload.InstanceID || target.Revision != payload.Revision) {
		return "目标实例或映像修订已变化或未知"
	}
	if payload.InstanceID != "" && (payload.LineageID != target.LineageID || payload.V0SHA256 != target.V0SHA256 || payload.ContentSHA256 != target.ContentSHA256) {
		return "映像家族、根还原点或内容指纹已改变，请刷新后重试"
	}
	payload.InstanceID, payload.Revision = target.ID, target.Revision
	payload.LineageID, payload.V0SHA256, payload.ContentSHA256 = target.LineageID, target.V0SHA256, target.ContentSHA256
	return ""
}

func (device deviceState) plan(kind string, payload *fleet.Payload) (step, state, reason string) {
	if kind == "wake" {
		return kind, "sending", ""
	}
	if !device.Online {
		return kind, "blocked", "终端离线，请上线后重新提交"
	}
	step = kind
	if (kind == "reboot" || kind == "shutdown") && payload.DelaySeconds == fleet.FastPowerSeconds && (device.InstanceID != "cloudos" || !slices.Contains(device.Capabilities, "fast_power")) {
		return step, "blocked", "此终端不支持快速电源操作，请选择分钟延时"
	}
	if kind == "lan_sender" || kind == "lan_receiver" {
		if device.InstanceID != "cloudos" || !slices.Contains(device.Capabilities, "lan_prepare") {
			return step, "blocked", "CloudOS 同传未授权或忙碌"
		}
		for _, item := range device.Systems {
			if item.LANEligible && item.ID == payload.InstanceID && lanPayload(item) == *payload && fleet.CompareImage(item, device.Terminal).State == "current" {
				return step, "queued", ""
			}
		}
		return step, "blocked", "同传映像已变化，请重新预检"
	}
	if kind == "boot_system" || kind == "enter_cloudos" {
		if device.InstanceID == "legacy" || !slices.Contains(device.Bindings, fleet.Binding{InstanceID: "cloudos", OS: "cloudos"}) {
			return step, "blocked", "请先完成系统配对"
		}
		if kind == "boot_system" {
			if issue := device.resolve(payload); issue != "" {
				return step, "blocked", issue
			}
			if payload.InstanceID == device.InstanceID {
				return step, "skipped", "当前已是指定系统和模式"
			}
		} else if device.InstanceID == "cloudos" {
			return step, "skipped", "已在 CloudOS"
		}
		if device.InstanceID != "cloudos" {
			step = "enter_cloudos"
		}
	}
	if device.InstanceID == "cloudos" && (step == "notify" || step == "assist") || (device.InstanceID != "legacy" || len(device.Capabilities) > 0) && !slices.Contains(device.Capabilities, step) {
		return step, "blocked", "当前系统未授权或不支持该操作"
	}
	return step, "queued", ""
}

func enqueue(tx *sql.Tx, device deviceState, cmd fleet.Command, batch string) (int64, error) {
	step, state, reason := device.plan(cmd.Type, &cmd.Payload)
	now := stamp()
	expires := now + taskTTL
	if state == "queued" && (cmd.Type == "boot_system" || cmd.Type == "enter_cloudos" || cmd.Type == "reboot" || cmd.Type == "shutdown") {
		var busy bool
		err := tx.QueryRow(busyQuery, device.ID, now).Scan(&busy)
		if err != nil {
			return 0, err
		}
		if busy {
			state, reason = "blocked", "已有电源或切换任务，请核对结果"
		}
	}
	if cmd.Type == "boot_system" || cmd.Type == "enter_cloudos" {
		expires = now + 3*taskTTL
	}
	var job int64
	err := tx.QueryRow(`INSERT INTO task(target,kind,payload,status,message,created,updated) VALUES(?,?,?,?,?,?,?) RETURNING id`, device.ID, cmd.Type, marshal(cmd.Payload), state, reason, now, now).Scan(&job)
	if err != nil {
		return 0, err
	}
	_, err = tx.Exec(`INSERT INTO route(job,batch,device,owner,boot,step,expires) VALUES(?,?,?,?,?,?,?)`, job, batch, device.ID, device.InstanceID, device.boot, step, expires)
	return job, err
}

func finish(tx *sql.Tx, job int64, status, message string) error {
	if _, err := tx.Exec(`UPDATE task SET status=?,message=?,progress=CASE WHEN ?='verified' THEN 100 ELSE progress END,updated=? WHERE id=?`, status, message, status, stamp(), job); err != nil {
		return err
	}
	return record(tx, "cluster", "route", fmt.Sprintf("#%d %s", job, status))
}

func expire(tx *sql.Tx, device int64) error {
	now := stamp()
	_, err := tx.Exec(`UPDATE task SET status=CASE WHEN status='queued' THEN 'expired' ELSE 'uncertain' END,message=CASE WHEN status='queued' THEN '未领取，任务已过期' ELSE '等待回执超时，需核对实际状态' END,updated=? WHERE status IN ('queued','running','waiting_cloudos','waiting_guest') AND id IN (SELECT job FROM route WHERE expires<=? AND (?=0 OR device=?))`, now, now, device, device)
	return err
}

func (current endpoint) advance(tx *sql.Tx, input beat) (string, error) {
	var job int64
	var kind, status, proof, challenge, owner, originBoot string
	var raw []byte
	err := tx.QueryRow(`SELECT t.id,t.kind,t.status,t.payload,r.proof_boot,r.challenge,r.owner,r.boot FROM task t JOIN route r ON r.job=t.id WHERE t.target=? AND t.status IN ('waiting_cloudos','waiting_guest')`, current.device).Scan(&job, &kind, &status, &raw, &proof, &challenge, &owner, &originBoot)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var payload fleet.Payload
	if err = json.Unmarshal(raw, &payload); err != nil {
		return "", err
	}
	if current.instance == owner && input.Boot == originBoot {
		return "", nil
	}
	expected := payload.InstanceID
	if status == "waiting_cloudos" {
		expected = "cloudos"
	}
	if current.instance != expected || proof != "" && proof != input.Boot {
		message := fmt.Sprintf("等待 %s 时检测到 %s 新启动会话，未证实切换。请核对默认引导、启动记录和代理状态，未自动重试。", expected, current.instance)
		return "", finish(tx, job, "uncertain", message)
	}
	if status == "waiting_cloudos" && current.os == "cloudos" {
		if kind == "enter_cloudos" {
			return "", finish(tx, job, "verified", "CloudOS 已上线")
		}
		device, err := loadDevice(tx, current.device)
		if err != nil {
			return "", err
		}
		step, state, reason := device.plan(kind, &payload)
		if state != "queued" {
			return "", finish(tx, job, state, reason)
		}
		if _, err = tx.Exec(`UPDATE route SET owner=?,boot=?,step=? WHERE job=?`, current.instance, input.Boot, step, job); err != nil {
			return "", err
		}
		return "", finish(tx, job, "queued", "CloudOS 已上线，等待领取启动任务")
	}
	if proof == input.Boot && challenge != "" {
		if matches(input.Handoff, challenge) {
			return "", finish(tx, job, "verified", "目标 Guestool 已上线并确认新会话")
		}
		return challenge, nil
	}
	challenge = secret()
	_, err = tx.Exec(`UPDATE route SET challenge=?,proof_boot=? WHERE job=?`, challenge, input.Boot, job)
	return challenge, err
}

type delivery struct {
	ID         int64  `json:"id"`
	TerminalID int64  `json:"terminal_id"`
	Type       string `json:"type"`
	Payload    string `json:"payload_json"`
}

func (current endpoint) claim(tx *sql.Tx, boot string) ([]delivery, error) {
	jobs := []delivery{}
	if current.instance != current.active || current.boot != boot || boot == "" && current.instance != "legacy" {
		return jobs, nil
	}
	rows, err := tx.Query(`SELECT t.id,t.target,t.kind,t.payload FROM task t JOIN route r ON t.id=r.job WHERE t.target=? AND r.owner=? AND r.boot=? AND t.status='queued' ORDER BY t.id LIMIT 32`, current.device, current.instance, boot)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var pending []delivery
	for rows.Next() {
		var item delivery
		if err = rows.Scan(&item.ID, &item.TerminalID, &item.Type, &item.Payload); err != nil {
			return nil, err
		}
		pending = append(pending, item)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if len(pending) == 0 {
		return jobs, nil
	}
	device, err := loadDevice(tx, current.device)
	if err != nil {
		return nil, err
	}
	for _, item := range pending {
		var payload fleet.Payload
		if err = json.Unmarshal([]byte(item.Payload), &payload); err != nil {
			return nil, err
		}
		step, state, reason := device.plan(item.Type, &payload)
		if state != "queued" {
			if err = finish(tx, item.ID, state, reason); err != nil {
				return nil, err
			}
			continue
		}
		item.Type = step
		switch step {
		case "enter_cloudos":
			item.Payload = marshal(fleet.Payload{DelaySeconds: 60})
			err = finish(tx, item.ID, "waiting_cloudos", "等待 CloudOS 新会话上线")
		case "boot_system":
			err = finish(tx, item.ID, "waiting_guest", "启动任务已下发，等待目标 Guestool 核验")
		default:
			err = finish(tx, item.ID, "running", "已下发，等待终端回执")
		}
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, item)
	}
	return jobs, nil
}
