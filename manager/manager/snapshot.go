package manager

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"clouddesktop/shared/fleet"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

func readRows(tx *sql.Tx, query string, read func(*sql.Rows) error, args ...any) error {
	rows, err := tx.Query(query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err = read(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

func (srv *server) snapshot() (fleet.Snapshot, error) {
	var result fleet.Snapshot
	if message := srv.discoveryError.Load(); message != nil {
		result.DiscoveryError = *message
	}
	tx, err := srv.db.Begin()
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	if err = expire(tx, 0); err != nil {
		return result, err
	}
	if err = readRows(tx, `SELECT id,name,ip,mac,os,instance FROM join_queue WHERE approved=0 AND expires>? ORDER BY name,mac,id`, func(row *sql.Rows) error {
		var item fleet.PendingDevice
		if err := row.Scan(&item.ID, &item.Name, &item.IP, &item.MAC, &item.OS, &item.InstanceID); err != nil {
			return err
		}
		result.Pending = append(result.Pending, item)
		return nil
	}, stamp()); err != nil {
		return result, err
	}
	err = readRows(tx, deviceQuery+" ORDER BY t.id", func(row *sql.Rows) error {
		var device deviceState
		if err := device.scan(row); err != nil {
			return err
		}
		device.Inventory.PublicConnection = srv.publicConnection(device.Online)
		result.Terminals = append(result.Terminals, device.Terminal)
		return nil
	})
	if err != nil {
		return result, err
	}
	err = readRows(tx, "SELECT id,target,kind,payload,status,message,progress,created,updated,COALESCE(batch,'') FROM task LEFT JOIN route ON job=id ORDER BY id DESC LIMIT 512", func(row *sql.Rows) error {
		var task fleet.Task
		var payload []byte
		var created, updated int64
		if err := row.Scan(&task.ID, &task.TerminalID, &task.Type, &payload, &task.Status, &task.Message, &task.Progress, &created, &updated, &task.Batch); err != nil {
			return err
		}
		task.CreatedAt = time.UnixMilli(created)
		task.UpdatedAt = time.UnixMilli(updated)
		if err := json.Unmarshal(payload, &task.Payload); err != nil {
			return err
		}
		result.Tasks = append(result.Tasks, task)
		return nil
	})
	if err != nil {
		return result, err
	}
	err = readRows(tx, "SELECT stamp,actor,action,detail FROM audit ORDER BY id DESC LIMIT 500", func(row *sql.Rows) error {
		var event fleet.Audit
		var at int64
		if err := row.Scan(&at, &event.Actor, &event.Action, &event.Detail); err != nil {
			return err
		}
		event.At = time.UnixMilli(at)
		result.Audit = append(result.Audit, event)
		return nil
	})
	if err != nil {
		return result, err
	}
	return result, tx.Commit()
}

func (srv *server) publicConnection(online bool) string {
	if !online {
		return ""
	}
	if strings.TrimSpace(srv.config.PublicURL) != "" {
		return "已连接"
	}
	return "局域网"
}

func (srv *server) watch(writer http.ResponseWriter, req *http.Request) {
	conn, err := websocket.Accept(writer, req, nil)
	if err != nil {
		return
	}
	defer conn.CloseNow()
	ctx := conn.CloseRead(req.Context())
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		state, err := srv.snapshot()
		if err != nil {
			return
		}
		writeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err = wsjson.Write(writeCtx, conn, state)
		cancel()
		if err != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-srv.ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
