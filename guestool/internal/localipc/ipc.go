package localipc

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"sync"
	"time"

	"clouddesktop/shared/fleet"
)

const timeout = 10 * time.Second

var (
	ErrUnavailable = errors.New("guestool service unavailable or access denied")
	ErrSettings    = errors.New("settings rejected; check settings and administrator rights")
	ErrDecision    = errors.New("invalid or stale assistance decision")
)

type Handler interface {
	Status() fleet.LocalStatus
	Configure(fleet.Settings) error
	Respond(int64, string) error
}

type request struct {
	Op       string          `json:"op"`
	TaskID   int64           `json:"task_id,omitempty"`
	Decision string          `json:"decision,omitempty"`
	Settings *fleet.Settings `json:"settings,omitempty"`
}

type response struct {
	OK     bool               `json:"ok"`
	Status *fleet.LocalStatus `json:"status,omitempty"`
	Error  string             `json:"error,omitempty"`
}

func Status(ctx context.Context) (fleet.LocalStatus, error) {
	reply, err := call(ctx, request{Op: "status"})
	if err != nil {
		return fleet.LocalStatus{}, err
	}
	if reply.Status == nil {
		return fleet.LocalStatus{}, ErrUnavailable
	}
	return *reply.Status, nil
}

func Configure(ctx context.Context, settings fleet.Settings) error {
	_, err := call(ctx, request{Op: "configure", Settings: &settings})
	return err
}

func Respond(ctx context.Context, taskID int64, decision string) error {
	if !validDecision(taskID, decision) {
		return ErrDecision
	}
	_, err := call(ctx, request{Op: "respond", TaskID: taskID, Decision: decision})
	return err
}

func validDecision(id int64, decision string) bool {
	return id > 0 && (decision == "accept" || decision == "reject" || decision == "end")
}

func call(ctx context.Context, req request) (response, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	conn, err := dial(ctx, req.Op == "configure")
	if err != nil {
		if ctx.Err() != nil {
			return response{}, ctx.Err()
		}
		return response{}, ErrUnavailable
	}
	defer conn.Close()
	return exchange(ctx, conn, req)
}

func exchange(ctx context.Context, conn net.Conn, req request) (response, error) {
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	var reply response
	if json.NewEncoder(conn).Encode(req) != nil || json.NewDecoder(io.LimitReader(conn, 1<<20)).Decode(&reply) != nil {
		if ctx.Err() != nil {
			return response{}, ctx.Err()
		}
		return response{}, ErrUnavailable
	}
	if !reply.OK || reply.Error != "" {
		switch reply.Error {
		case "settings":
			return response{}, ErrSettings
		case "decision":
			return response{}, ErrDecision
		default:
			return response{}, ErrUnavailable
		}
	}
	return reply, nil
}

func dispatch(reader io.Reader, privileged bool, handler Handler) response {
	invalid := response{Error: "invalid"}
	line, err := bufio.NewReader(io.LimitReader(reader, 64<<10)).ReadBytes('\n')
	if err != nil {
		return invalid
	}
	var req request
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&req) != nil || decoder.Decode(new(any)) != io.EOF || privileged != (req.Op == "configure") {
		return invalid
	}
	switch req.Op {
	case "status":
		if req.Settings != nil || req.TaskID != 0 || req.Decision != "" {
			return invalid
		}
		status := handler.Status()
		return response{OK: true, Status: &status}
	case "configure":
		if req.Settings == nil || req.TaskID != 0 || req.Decision != "" || handler.Configure(*req.Settings) != nil {
			return response{Error: "settings"}
		}
	case "respond":
		if req.Settings != nil || !validDecision(req.TaskID, req.Decision) || handler.Respond(req.TaskID, req.Decision) != nil {
			return response{Error: "decision"}
		}
	default:
		return invalid
	}
	return response{OK: true}
}

type endpoints struct {
	desktop  net.Listener
	settings net.Listener
	lock     io.Closer
}

func (pair endpoints) close() {
	pair.desktop.Close()
	pair.settings.Close()
	if pair.lock != nil {
		pair.lock.Close()
	}
}

func Serve(ctx context.Context, handler Handler) error {
	pair, err := listen()
	if err != nil {
		return err
	}
	defer pair.close()
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make(chan error, 2)
	go func() { results <- serveListener(child, pair.desktop, false, handler) }()
	go func() { results <- serveListener(child, pair.settings, true, handler) }()
	err = <-results
	cancel()
	<-results
	if ctx.Err() != nil {
		return nil
	}
	return err
}

func serveListener(ctx context.Context, listener net.Listener, privileged bool, handler Handler) error {
	stop := context.AfterFunc(ctx, func() { listener.Close() })
	defer stop()
	var workers sync.WaitGroup
	defer workers.Wait()
	slots := make(chan struct{}, 16)
	for {
		conn, err := listener.Accept()
		if err != nil {
			return err
		}
		if !authorized(conn, privileged) {
			conn.Close()
			continue
		}
		select {
		case slots <- struct{}{}:
		default:
			conn.Close()
			continue
		}
		workers.Go(func() {
			defer func() { <-slots }()
			defer conn.Close()
			stopConn := context.AfterFunc(ctx, func() { conn.Close() })
			defer stopConn()
			if conn.SetDeadline(time.Now().Add(timeout)) == nil {
				json.NewEncoder(conn).Encode(dispatch(conn, privileged, handler))
			}
		})
	}
}
