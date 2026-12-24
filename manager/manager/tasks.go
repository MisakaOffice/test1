package manager

import (
	"database/sql"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"clouddesktop/shared/fleet"
)

const taskTTL = int64(5 * time.Minute / time.Millisecond)

func validCommand(cmd fleet.Command) bool {
	if len(cmd.IDs) == 0 || len(cmd.IDs) > 512 || !clean(cmd.Payload.Message, 1024) {
		return false
	}
	seen := make(map[int64]bool)
	for _, id := range cmd.IDs {
		if id <= 0 || seen[id] {
			return false
		}
		seen[id] = true
	}
	delay := cmd.Payload.DelaySeconds
	if cmd.Type == "boot_system" {
		alias := cmd.Payload.Alias
		return alias != "" && strings.TrimSpace(alias) == alias && clean(alias, 128) && (cmd.Payload.Mode == "persist" || cmd.Payload.Mode == "restore") && cmd.Payload == (fleet.Payload{Alias: alias, Mode: cmd.Payload.Mode})
	}
	if cmd.Payload != (fleet.Payload{Message: cmd.Payload.Message, DelaySeconds: delay}) {
		return false
	}
	switch cmd.Type {
	case "reboot", "shutdown":
		return (delay == fleet.FastPowerSeconds || delay >= 60 && delay <= 3600 && delay%60 == 0) && cmd.Payload.Message == ""
	case "cancel_shutdown", "wake", "enter_cloudos":
		return delay == 0 && cmd.Payload.Message == ""
	case "notify":
		return delay == 0 && strings.TrimSpace(cmd.Payload.Message) != ""
	case "assist":
		return delay == 0
	}
	return false
}

func (srv *server) mutate(req *http.Request, actor string) error {
	if req.Method != "POST" {
		return missing
	}
	switch req.URL.Path {
	case "/api/manage/resolve":
		var input struct {
			Job    int64
			Action string
		}
		if decode(req, &input) != nil || input.Job <= 0 {
			return invalid
		}
		var from, to, message string
		switch input.Action {
		case "cancel":
			from, to, message = "queued", "cancelled", "已取消未下发的步骤"
		case "acknowledge":
			from, to, message = "uncertain", "unverified", "已人工核对并解除锁定，未自动证实结果"
		default:
			return invalid
		}
		tx, err := srv.db.BeginTx(req.Context(), nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if err = expire(tx, 0); err != nil {
			return err
		}
		res, err := tx.Exec(`UPDATE task SET status=?,message=?,updated=? WHERE id=? AND status=?`, to, message, stamp(), input.Job, from)
		if err != nil {
			return err
		}
		if count, _ := res.RowsAffected(); count != 1 {
			return rejection{409, "task state changed; refresh before resolving"}
		}
		if err = record(tx, actor, input.Action, fmt.Sprintf("#%d %s", input.Job, to)); err != nil {
			return err
		}
		return tx.Commit()
	case "/api/manage/edit":
		var edit fleet.Edit
		if decode(req, &edit) != nil || edit.ID <= 0 || (!edit.Remove && (strings.TrimSpace(edit.Name) == "" || !clean(edit.Name, 128) || !clean(edit.Group, 128))) {
			return invalid
		}
		tx, err := srv.db.BeginTx(req.Context(), nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		var res sql.Result
		action := "edit"
		if edit.Remove {
			action = "remove"
			res, err = tx.Exec("DELETE FROM terminal WHERE id=?", edit.ID)
			if err == nil {
				_, err = tx.Exec("UPDATE task SET status='cancelled',updated=? WHERE target=? AND status IN ('queued','running','waiting_cloudos','waiting_guest','opened')", stamp(), edit.ID)
			}
		} else {
			res, err = tx.Exec("UPDATE terminal SET name=?,team=? WHERE id=?", strings.TrimSpace(edit.Name), strings.TrimSpace(edit.Group), edit.ID)
		}
		if err != nil {
			return err
		}
		if count, _ := res.RowsAffected(); count != 1 {
			return missing
		}
		if err = record(tx, actor, action, fmt.Sprintf("device:%d", edit.ID)); err != nil {
			return err
		}
		if err = tx.Commit(); err == nil && edit.Remove {
			srv.wakeTasks(edit.ID)
		}
		return err
	case "/api/manage/dispatch":
		var cmd fleet.Command
		if decode(req, &cmd) != nil || !validCommand(cmd) {
			return invalid
		}
		tx, err := srv.db.BeginTx(req.Context(), nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		wakeTargets := map[int64]string{}
		batch := secret()[:16]
		if err = expire(tx, 0); err != nil {
			return err
		}
		for _, target := range cmd.IDs {
			device, err := loadDevice(tx, target)
			if err != nil {
				return err
			}
			job, err := enqueue(tx, device, cmd, batch)
			if err != nil {
				return err
			}
			if cmd.Type == "wake" {
				wakeTargets[job] = device.Inventory.MAC
			}
			if err = record(tx, actor, cmd.Type, fmt.Sprintf("device:%d #%d", target, job)); err != nil {
				return err
			}
		}
		if err = tx.Commit(); err != nil {
			return err
		}
		for _, target := range cmd.IDs {
			srv.wakeTasks(target)
		}
		for job, mac := range wakeTargets {
			status, message := "sent", "唤醒包已发送，开机结果请查看终端心跳"
			if err = sendWake(mac); err != nil {
				status, message = "failed", err.Error()
			}
			if _, err = srv.db.Exec("UPDATE task SET status=?,message=?,updated=? WHERE id=?", status, message, stamp(), job); err != nil {
				return err
			}
		}
		return nil
	}
	return missing
}

func wakeFrame(address string) ([]byte, error) {
	mac, err := net.ParseMAC(address)
	if err != nil || len(mac) != 6 {
		return nil, invalid
	}
	packet := []byte{255, 255, 255, 255, 255, 255}
	for range 16 {
		packet = append(packet, mac...)
	}
	return packet, nil
}

func sendWake(address string) error {
	packet, err := wakeFrame(address)
	if err != nil {
		return err
	}
	conn, err := net.DialTimeout("udp4", "255.255.255.255:9", time.Second)
	if err != nil {
		return err
	}
	defer conn.Close()
	if err = conn.SetWriteDeadline(time.Now().Add(time.Second)); err != nil {
		return err
	}
	_, err = conn.Write(packet)
	return err
}
