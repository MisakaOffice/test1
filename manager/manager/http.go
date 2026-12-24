package manager

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"

	"clouddesktop/shared/fleet"
)

type rejection struct {
	code   int
	reason string
}

func (issue rejection) Error() string { return issue.reason }

var unauthorized = rejection{401, "invalid credential"}
var invalid = rejection{400, "invalid request"}
var missing = rejection{404, "not found"}

func decode(req *http.Request, out any) error {
	decoder := json.NewDecoder(req.Body)
	if decoder.Decode(out) != nil || decoder.Decode(&struct{}{}) != io.EOF {
		return invalid
	}
	return nil
}

func clean(text string, limit int) bool {
	return len(text) <= limit && strings.IndexFunc(text, unicode.IsControl) < 0
}
func marshal(data any) string { encoded, _ := json.Marshal(data); return string(encoded) }
func stamp() int64            { return time.Now().UnixMilli() }

func (srv *server) ServeHTTP(writer http.ResponseWriter, req *http.Request) {
	writer.Header().Set("Cache-Control", "no-store")
	writer.Header().Set("X-Content-Type-Options", "nosniff")
	limit := int64(65536)
	if req.Method == "POST" && req.URL.Path == "/api/agent/heartbeat" {
		limit = 512 << 10
	}
	req.Body = http.MaxBytesReader(writer, req.Body, limit)
	header := req.Header.Get("Authorization")
	token := ""
	if strings.HasPrefix(header, "Bearer ") {
		token = strings.TrimPrefix(header, "Bearer ")
	}
	var result any
	var err error
	if strings.HasPrefix(req.URL.Path, "/api/manage/") {
		role := "admin"
		if matches(token, srv.config.ViewerToken) {
			role = "viewer"
		} else if !matches(token, srv.config.AdminToken) {
			http.Error(writer, unauthorized.Error(), 401)
			return
		}
		switch req.Method + " " + req.URL.Path {
		case "POST /api/manage/lan/plan":
			result, err = srv.lan(req, "")
		case "GET /api/manage/snapshot":
			result, err = srv.snapshot()
		case "GET /api/manage/watch":
			srv.watch(writer, req)
			return
		default:
			if role != "admin" {
				err = rejection{403, "read only"}
			} else {
				host, _, _ := net.SplitHostPort(req.RemoteAddr)
				if strings.HasPrefix(req.URL.Path, "/api/manage/join/") {
					result, err = srv.manageJoin(req, "admin@"+host)
				} else if req.Method == "POST" && req.URL.Path == "/api/manage/lan/prepare" {
					result, err = srv.lan(req, "admin@"+host)
				} else if req.Method == "POST" && (req.URL.Path == "/api/manage/pair" || req.URL.Path == "/api/manage/revoke") {
					result, err = srv.pair(req, "admin@"+host)
				} else {
					err = srv.mutate(req, "admin@"+host)
				}
			}
		}
	} else if req.Method == "POST" && req.URL.Path == "/api/agent/register" {
		result, err = srv.register(req)
	} else if strings.HasPrefix(req.URL.Path, "/api/agent/") && token != "" {
		result, err = srv.agent(req, hash(token))
	} else {
		err = unauthorized
	}
	if err != nil {
		var issue rejection
		if errors.Is(err, sql.ErrNoRows) {
			issue = missing
		} else if !errors.As(err, &issue) {
			issue = rejection{500, "storage or delivery error"}
		}
		http.Error(writer, issue.reason, issue.code)
		return
	}
	writer.Header().Set("Content-Type", "application/json")
	if result == nil {
		result = struct{}{}
	}
	json.NewEncoder(writer).Encode(result)
}

func record(tx *sql.Tx, actor, action, detail string) error {
	_, err := tx.Exec("INSERT INTO audit(stamp,actor,action,detail) VALUES(?,?,?,?)", stamp(), actor, action, detail)
	return err
}

func (srv *server) register(req *http.Request) (any, error) {
	var input struct {
		Name, MAC, Hostname, IP string
		Mode                    string          `json:"agent_mode"`
		Instance                string          `json:"instance_id"`
		OS                      string          `json:"current_system"`
		Token                   string          `json:"enrollment_token"`
		Inventory               fleet.Inventory `json:"inventory"`
	}
	if err := decode(req, &input); err != nil {
		return nil, err
	}
	first := matches(input.Token, srv.config.EnrollmentToken)
	if !first && len(input.Token) != 64 {
		return nil, unauthorized
	}
	if input.Mode == "cloudos" && input.Instance == "cloudos" {
		input.OS = "cloudos"
	} else if input.Mode == "guest" && input.Instance == "" {
		input.Instance, input.OS = "legacy", "guest"
	} else if input.Mode != "guest" || !guestOS(input.OS) || !validInstance(input.Instance) {
		return nil, invalid
	}
	mac, err := net.ParseMAC(input.MAC)
	if err != nil || len(mac) != 6 || mac[0]&1 != 0 || mac.String() == "00:00:00:00:00:00" || strings.TrimSpace(input.Name) == "" || !clean(input.Name, 128) {
		return nil, invalid
	}
	input.Inventory.MAC = mac.String()
	if input.Inventory.IP == "" {
		input.Inventory.IP = input.IP
	}
	if input.Inventory.Hostname == "" {
		input.Inventory.Hostname = input.Hostname
	}
	token := secret()
	tx, err := srv.db.BeginTx(req.Context(), nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var id int64
	if first {
		err = tx.QueryRow(`INSERT INTO terminal(mac,token,name,inventory) VALUES(?,?,?,?) ON CONFLICT(mac) DO NOTHING RETURNING id`, mac.String(), hash(token), input.Name, marshal(input.Inventory)).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, rejection{409, "device already enrolled; use a one-time pairing code"}
		}
		if err == nil {
			_, err = tx.Exec(`INSERT INTO active(device,instance,systems) VALUES(?,?,'null')`, id, input.Instance)
		}
	} else {
		err = tx.QueryRow(`DELETE FROM pairing WHERE code=? AND os=? AND instance=? AND expires>? AND device IN (SELECT id FROM terminal WHERE mac=?) RETURNING device`, hash(input.Token), input.OS, input.Instance, stamp(), mac.String()).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, unauthorized
		}
	}
	if err != nil {
		return nil, err
	}
	if _, err = tx.Exec(`INSERT INTO binding(device,instance,os,credential) VALUES(?,?,?,?)`, id, input.Instance, input.OS, hash(token)); err != nil {
		return nil, err
	}
	if err = record(tx, fmt.Sprintf("device:%d", id), "register", mac.String()+" "+input.Instance); err != nil {
		return nil, err
	}
	return map[string]any{"terminal_id": id, "terminal_token": token}, tx.Commit()
}

func (srv *server) agent(req *http.Request, credential string) (any, error) {
	wait := req.Method == "GET" && req.URL.Path == "/api/agent/tasks" && req.URL.Query().Get("wait") == "1"
	result, signal, err := srv.agentTransaction(req, credential, wait)
	if err != nil || signal == nil {
		return result, err
	}
	select {
	case <-req.Context().Done():
		return nil, req.Context().Err()
	case <-srv.ctx.Done():
		return result, nil
	case <-time.After(5 * time.Second):
		return result, nil
	case <-signal:
		result, _, err = srv.agentTransaction(req, credential, false)
		return result, err
	}
}

func (srv *server) wakeTasks(device int64) {
	if signal, ok := srv.waiting.LoadAndDelete(device); ok {
		close(signal.(chan struct{}))
	}
}

func (srv *server) agentTransaction(req *http.Request, credential string, wait bool) (any, <-chan struct{}, error) {
	tx, err := srv.db.BeginTx(req.Context(), nil)
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()
	var current endpoint
	err = tx.QueryRow(`SELECT b.device,b.instance,b.os,b.boot,a.instance FROM binding b JOIN active a ON a.device=b.device WHERE b.credential=?`, credential).Scan(&current.device, &current.instance, &current.os, &current.boot, &current.active)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, unauthorized
	}
	if err != nil {
		return nil, nil, err
	}
	if err = expire(tx, current.device); err != nil {
		return nil, nil, err
	}
	var result any
	var signal chan struct{}
	switch req.Method + " " + req.URL.Path {
	case "POST /api/agent/heartbeat":
		result, err = current.heartbeat(tx, req)
	case "GET /api/agent/tasks":
		boot := req.URL.Query().Get("boot_id")
		var jobs []delivery
		jobs, err = current.claim(tx, boot)
		result = jobs
		if err == nil && wait && len(jobs) == 0 && current.active == current.instance && current.boot == boot && boot != "" {
			value, _ := srv.waiting.LoadOrStore(current.device, make(chan struct{}))
			signal = value.(chan struct{})
		}
	default:
		err = current.progress(tx, req)
	}
	if err != nil {
		return nil, nil, err
	}
	return result, signal, tx.Commit()
}

func (currentAgent endpoint) progress(tx *sql.Tx, req *http.Request) error {
	id := currentAgent.device
	parts := strings.Split(strings.TrimPrefix(req.URL.Path, "/api/agent/tasks/"), "/")
	if req.Method != "POST" || len(parts) != 2 || parts[1] != "progress" {
		return missing
	}
	job, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || job <= 0 {
		return invalid
	}
	var progress struct {
		Status, Message string
		Progress        int
		Error           string `json:"error_message"`
	}
	if decode(req, &progress) != nil || progress.Progress < 0 || progress.Progress > 100 {
		return invalid
	}
	if progress.Message == "" {
		progress.Message = progress.Error
	}
	if !clean(progress.Message, 2048) {
		return invalid
	}
	switch progress.Status {
	case "running", "success", "failed", "rejected", "scheduled", "opened", "ended", "uncertain":
	default:
		return invalid
	}
	var current, kind, owner, boot string
	if err = tx.QueryRow(`SELECT t.status,t.kind,r.owner,r.boot FROM task t JOIN route r ON r.job=t.id WHERE t.id=? AND t.target=?`, job, id).Scan(&current, &kind, &owner, &boot); err != nil {
		return err
	}
	if owner != currentAgent.instance || currentAgent.active != owner || boot != currentAgent.boot {
		return rejection{409, "wrong system instance or boot session"}
	}
	if kind == "boot_system" || kind == "enter_cloudos" {
		if current != "waiting_cloudos" && current != "waiting_guest" {
			return rejection{409, "handoff no longer active"}
		}
		if progress.Status == "failed" || progress.Status == "rejected" || progress.Status == "uncertain" {
			return finish(tx, job, progress.Status, progress.Message)
		}
		if progress.Status != "scheduled" && progress.Status != "running" {
			return rejection{409, "requires a verified target heartbeat"}
		}
		return nil
	}
	if current == progress.Status && current != "running" {
		return nil
	}
	if current != "running" && !(current == "opened" && progress.Status == "ended") {
		return rejection{409, "task already finalized"}
	}
	if (progress.Status == "opened" || progress.Status == "ended") && kind != "assist" {
		return invalid
	}
	if progress.Status == "scheduled" && kind != "reboot" && kind != "shutdown" {
		return invalid
	}
	if kind == "cancel_shutdown" && progress.Status == "success" {
		if _, err = tx.Exec(`UPDATE task SET status='cancelled',message='终端已接受取消电源计划请求',updated=? WHERE target=? AND kind IN ('reboot','shutdown') AND status='scheduled' AND updated+json_extract(payload,'$.delay_seconds')*1000>? AND id IN (SELECT job FROM route WHERE owner=? AND boot=?)`, stamp(), id, stamp(), owner, boot); err != nil {
			return err
		}
	}
	if _, err = tx.Exec(`UPDATE task SET status=?,progress=?,message=?,updated=? WHERE id=?`, progress.Status, progress.Progress, progress.Message, stamp(), job); err != nil {
		return err
	}
	if err = record(tx, fmt.Sprintf("device:%d", id), kind, fmt.Sprintf("#%d %s", job, progress.Status)); err != nil {
		return err
	}
	return nil
}
