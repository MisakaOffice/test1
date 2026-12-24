package manager

import (
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"
	"unicode"

	"clouddesktop/shared/autojoin"
	"clouddesktop/shared/fleet"
)

type deployPass struct {
	Pin    string `json:"pin"`
	MAC    string `json:"mac"`
	Digest string `json:"digest"`
}

var joinConflict = rejection{409, "设备已有绑定、实例不匹配或请求已过期，请刷新后核对"}

func joinMAC(value string) string {
	mac, err := net.ParseMAC(value)
	if err != nil || len(mac) != 6 || mac[0]&1 != 0 || mac.String() == "00:00:00:00:00:00" {
		return ""
	}
	return mac.String()
}

func (srv *server) manageJoin(req *http.Request, actor string) (any, error) {
	if srv.pin == "" {
		return nil, rejection{503, "自动接入未启用"}
	}
	if req.Method == "GET" && req.URL.Path == "/api/manage/join/pin" {
		return srv.pin, nil
	}
	tx, err := srv.db.BeginTx(req.Context(), nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	now := time.Now()
	switch req.Method + " " + req.URL.Path {
	case "POST /api/manage/join/approve":
		var ids []string
		if decode(req, &ids) != nil || len(ids) == 0 || len(ids) > 1024 {
			return nil, invalid
		}
		for _, id := range ids {
			var mac, instance string
			err = tx.QueryRow(`UPDATE join_queue SET approved=1,expires=? WHERE id=? AND approved=0 AND expires>? RETURNING mac,instance`, now.Add(5*time.Minute).UnixMilli(), id, now.UnixMilli()).Scan(&mac, &instance)
			if errors.Is(err, sql.ErrNoRows) {
				return nil, joinConflict
			}
			if err != nil {
				return nil, err
			}
			if err = record(tx, actor, "approve", mac+" "+instance); err != nil {
				return nil, err
			}
		}
	case "POST /api/manage/join/deployed":
		var pass deployPass
		if decode(req, &pass) != nil || pass.Pin != srv.pin || !fleet.ValidDigest(pass.Digest) || joinMAC(pass.MAC) == "" {
			return nil, invalid
		}
		mac := joinMAC(pass.MAC)
		if _, err = tx.Exec(`DELETE FROM deploy_pass WHERE expires<=? OR mac=?`, now.UnixMilli(), mac); err != nil {
			return nil, err
		}
		if _, err = tx.Exec(`INSERT INTO deploy_pass VALUES(?,?,?)`, pass.Digest, mac, now.Add(30*time.Minute).UnixMilli()); err != nil {
			return nil, err
		}
		if err = record(tx, actor, "deployed", mac); err != nil {
			return nil, err
		}
	default:
		return nil, missing
	}
	return nil, tx.Commit()
}

func (srv *server) joinHTTP(writer http.ResponseWriter, req *http.Request) {
	writer.Header().Set("Cache-Control", "no-store")
	req.Body = http.MaxBytesReader(writer, req.Body, 2048)
	var input autojoin.Request
	ip, _, err := net.SplitHostPort(req.RemoteAddr)
	if err != nil || req.Method != http.MethodPost || decode(req, &input) != nil {
		http.Error(writer, invalid.reason, 400)
		return
	}
	result, err := srv.join(req, input, ip)
	if err != nil {
		var issue rejection
		if !errors.As(err, &issue) {
			issue = rejection{500, "registration failed"}
		}
		http.Error(writer, issue.reason, issue.code)
		return
	}
	writer.Header().Set("Content-Type", "application/json")
	if result.TerminalID == 0 {
		writer.WriteHeader(http.StatusAccepted)
		return
	}
	json.NewEncoder(writer).Encode(result)
}

func (srv *server) join(req *http.Request, input autojoin.Request, ip string) (autojoin.Binding, error) {
	var result autojoin.Binding
	mac := joinMAC(input.MAC)
	if mac == "" || !fleet.ValidDigest(input.Secret) || input.Ticket != "" && !fleet.ValidDigest(input.Ticket) || strings.TrimSpace(input.Name) == "" || !clean(input.Name, 128) || strings.ContainsFunc(input.Name, func(char rune) bool { return unicode.Is(unicode.Cf, char) }) {
		return result, invalid
	}
	instance, system := input.InstanceID, input.OS
	if guestOS(system) && instance == "" {
		instance, system = "legacy", "guest"
	} else if !(guestOS(system) && validInstance(instance) || system == "cloudos" && instance == "cloudos") {
		return result, invalid
	}
	tx, err := srv.db.BeginTx(req.Context(), nil)
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	now := time.Now()
	if _, err = tx.Exec(`DELETE FROM join_queue WHERE expires<=?`, now.UnixMilli()); err != nil {
		return result, err
	}
	proof := hash(marshal([]string{input.Secret, mac, input.OS, instance, input.Name}))
	var id, reviewedInstance string
	var approved bool
	var delivered int64
	err = tx.QueryRow(`SELECT id,approved,device,instance FROM join_queue WHERE proof=?`, proof).Scan(&id, &approved, &delivered, &reviewedInstance)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return result, err
	}
	if delivered != 0 {
		result.TerminalID = delivered
		if reviewedInstance != "legacy" {
			result.InstanceID = reviewedInstance
		}
		result.Token = srv.joinToken(id, proof)
		var valid bool
		err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM binding WHERE device=? AND instance=? AND credential=?)`, delivered, reviewedInstance, hash(result.Token)).Scan(&valid)
		if err != nil {
			return autojoin.Binding{}, err
		}
		if !valid {
			return autojoin.Binding{}, joinConflict
		}
		return result, nil
	}
	var device int64
	err = tx.QueryRow(`SELECT id FROM terminal WHERE mac=?`, mac).Scan(&device)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return result, err
	}
	if device != 0 {
		if instance == "legacy" {
			var count int
			err = tx.QueryRow(`SELECT count(*),coalesce(min(sys.value->>'id'),'') FROM active,json_each(active.systems) AS sys WHERE device=? AND sys.value->>'os'=?`, device, input.OS).Scan(&count, &instance)
			if err != nil {
				return result, err
			}
			if count != 1 || !validInstance(instance) {
				return result, joinConflict
			}
			system = input.OS
		}
		var bound, known bool
		err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM binding WHERE device=? AND instance=?),EXISTS(SELECT 1 FROM active,json_each(active.systems) AS sys WHERE device=? AND sys.value->>'id'=? AND sys.value->>'os'=?)`, device, instance, device, instance, system).Scan(&bound, &known)
		if err != nil {
			return result, err
		}
		if bound || system != "cloudos" && !known {
			return result, joinConflict
		}
	}
	if id != "" && reviewedInstance != instance {
		return result, joinConflict
	}
	if id == "" {
		id = secret()[:32]
		insert, err := tx.Exec(`INSERT INTO join_queue(id,proof,name,mac,ip,os,instance,expires) SELECT ?,?,?,?,?,?,?,? WHERE (SELECT COUNT(*) FROM join_queue WHERE approved=0)<1024 AND (SELECT COUNT(*) FROM join_queue WHERE ip=? AND approved=0)<8`, id, proof, input.Name, mac, ip, input.OS, instance, now.Add(90*time.Second).UnixMilli(), ip)
		if err != nil {
			return result, err
		}
		if count, _ := insert.RowsAffected(); count != 1 {
			return result, rejection{429, "queue full"}
		}
	}
	if !approved && device == 0 && system == "cloudos" && input.Ticket != "" {
		pass, err := tx.Exec(`DELETE FROM deploy_pass WHERE digest=? AND mac=? AND expires>?`, hash(input.Ticket), mac, now.UnixMilli())
		if err != nil {
			return result, err
		}
		count, _ := pass.RowsAffected()
		approved = count == 1
	}
	if !approved {
		if _, err = tx.Exec(`UPDATE join_queue SET ip=?,expires=? WHERE id=?`, ip, now.Add(90*time.Second).UnixMilli(), id); err != nil {
			return result, err
		}
		return result, tx.Commit()
	}
	token := srv.joinToken(id, proof)
	if device == 0 {
		info := fleet.Inventory{Hostname: input.Name, MAC: mac, OS: input.OS, IP: ip}
		err = tx.QueryRow(`INSERT INTO terminal(mac,token,name,inventory) VALUES(?,?,?,?) RETURNING id`, mac, hash(token), input.Name, marshal(info)).Scan(&device)
		if err != nil {
			return result, err
		}
		if _, err = tx.Exec(`INSERT INTO active(device,instance,systems) VALUES(?,?,'null')`, device, instance); err != nil {
			return result, err
		}
	}
	if _, err = tx.Exec(`INSERT INTO binding(device,instance,os,credential) VALUES(?,?,?,?)`, device, instance, system, hash(token)); err != nil {
		return result, err
	}
	if _, err = tx.Exec(`DELETE FROM pairing WHERE device=? AND instance=?`, device, instance); err != nil {
		return result, err
	}
	if _, err = tx.Exec(`DELETE FROM join_queue WHERE mac=? AND instance=? AND id<>?`, mac, instance, id); err != nil {
		return result, err
	}
	if _, err = tx.Exec(`UPDATE join_queue SET approved=1,device=?,expires=? WHERE id=?`, device, now.Add(5*time.Minute).UnixMilli(), id); err != nil {
		return result, err
	}
	if err = record(tx, fmt.Sprintf("device:%d", device), "auto_join", mac+" "+instance); err != nil {
		return result, err
	}
	if instance != "legacy" {
		result.InstanceID = instance
	}
	result.TerminalID, result.Token = device, token
	return result, tx.Commit()
}

func (srv *server) joinToken(id, proof string) string {
	key := hmac.New(sha256.New, []byte(srv.config.AdminToken))
	key.Write([]byte("auto-join-v1:" + id + ":" + proof))
	return hex.EncodeToString(key.Sum(nil))
}
