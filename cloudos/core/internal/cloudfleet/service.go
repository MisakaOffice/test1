package cloudfleet

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"time"

	"clouddesktop/shared/autojoin"
	"clouddesktop/shared/fleet"
)

type service struct {
	taskWait          bool
	cfg               config
	state             credentials
	bootID, machineID string
	client            *http.Client
	join              func(context.Context, autojoin.Request, string) (autojoin.Binding, error)
	find              func(context.Context, string) (string, error)
	inventory         func(context.Context) ([]fleet.System, error)
	measure           func() (fleet.Inventory, fleet.Metrics)
	boot              func(context.Context, fleet.Payload) error
	prepareLAN        func(context.Context, string, fleet.Payload) (string, error)
	lanStatus         func(context.Context) (string, error)
	power             func(context.Context, string, int) error
	persist           func(credentials) error
}

type task struct {
	ID         int64  `json:"id"`
	TerminalID int64  `json:"terminal_id"`
	Type       string `json:"type"`
	Payload    string `json:"payload_json"`
}

func newClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	return &http.Client{Timeout: 10 * time.Second, Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

type httpStatus int

func (status httpStatus) Error() string { return fmt.Sprintf("fleet HTTP %d", status) }

func (agent *service) request(ctx context.Context, path string, input, output any) error {
	method := http.MethodGet
	var body io.Reader
	if input != nil {
		data, err := json.Marshal(input)
		if err != nil {
			return err
		}
		method, body = http.MethodPost, bytes.NewReader(data)
	}
	origin := agent.cfg.ServerURL
	if agent.cfg.AutoJoin {
		origin = agent.state.ServerURL
	}
	req, err := http.NewRequestWithContext(ctx, method, origin+"/api/agent/"+path, body)
	if err != nil {
		return errors.New("invalid fleet endpoint")
	}
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if path != "register" {
		req.Header.Set("Authorization", "Bearer "+agent.state.Token)
	}
	response, err := agent.client.Do(req)
	if err != nil {
		if agent.cfg.AutoJoin && ctx.Err() == nil {
			if err := agent.rediscover(ctx); err != nil {
				return err
			}
		}
		return errors.New("fleet connection failed; check network, TLS and server address")
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return httpStatus(response.StatusCode)
	}
	const size = 1 << 20
	data, err := io.ReadAll(io.LimitReader(response.Body, size+1))
	if err != nil || len(data) > size || output != nil && json.Unmarshal(data, output) != nil {
		return errors.New("invalid fleet response")
	}
	return nil
}

func (agent *service) commit(next credentials) error {
	if err := agent.persist(next); err != nil {
		return fmt.Errorf("save fleet state: %w", err)
	}
	agent.state = next
	return nil
}

func (agent *service) register(ctx context.Context, info fleet.Inventory) error {
	if agent.cfg.EnrollmentToken == "" {
		return errors.New("no fleet credential or pairing code")
	}
	body := map[string]any{"name": agent.cfg.Name, "mac": agent.cfg.MAC, "inventory": info, "enrollment_token": agent.cfg.EnrollmentToken, "agent_mode": "cloudos", "instance_id": "cloudos", "current_system": "cloudos"}
	var response struct {
		TerminalID int64  `json:"terminal_id"`
		Token      string `json:"terminal_token"`
	}
	if err := agent.request(ctx, "register", body, &response); err != nil {
		return fmt.Errorf("register: %w", err)
	}
	if response.TerminalID <= 0 || !validText(response.Token, 4096) {
		return errors.New("invalid fleet registration response")
	}
	return agent.commit(credentials{ServerURL: agent.cfg.ServerURL, MAC: agent.cfg.MAC, MachineID: agent.machineID, TerminalID: response.TerminalID, Token: response.Token})
}

func (agent *service) systems(ctx context.Context) ([]fleet.System, []string) {
	caps := []string{}
	if agent.cfg.AllowPower {
		caps = append(caps, "reboot", "shutdown", "cancel_shutdown", "fast_power")
	}
	probe, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	items, err := agent.inventory(probe)
	if err != nil {
		return nil, caps
	}
	if len(items) == 0 {
		return []fleet.System{}, caps
	}
	items = slices.Clone(items)
	for index := range items {
		if alias, ok := agent.cfg.Aliases[items[index].ID]; ok {
			items[index].Alias = alias
		}
	}
	if agent.cfg.AllowBoot {
		caps = append(caps, "boot_system")
	}
	return items, caps
}

func (agent *service) tick(ctx context.Context) error {
	agent.taskWait = false
	info, metrics := agent.measure()
	if agent.cfg.AutoJoin {
		if err := agent.connect(ctx); err != nil {
			return err
		}
	} else if agent.state.Token == "" {
		if err := agent.register(ctx, info); err != nil {
			return err
		}
	}
	systems, caps := agent.systems(ctx)
	transfer, caps := agent.transferState(ctx, caps)
	body := map[string]any{"status": "online_cloudos", "current_system": "cloudos", "instance_id": "cloudos", "boot_id": agent.bootID, "capabilities": caps, "systems": systems, "inventory": info, "metrics": metrics, "ip": info.IP, "lan_status": transfer}
	var reply struct {
		TerminalID int64 `json:"terminal_id"`
		TaskWait   bool  `json:"task_wait"`
	}
	if err := agent.request(ctx, "heartbeat", body, &reply); err != nil {
		return fmt.Errorf("heartbeat: %w", err)
	}
	if reply.TerminalID != agent.state.TerminalID {
		return errors.New("heartbeat terminal ID mismatch")
	}
	if err := agent.flush(ctx); err != nil {
		return err
	}
	var jobs []task
	path := "tasks?boot_id=" + url.QueryEscape(agent.bootID)
	if reply.TaskWait {
		path += "&wait=1"
	}
	if err := agent.request(ctx, path, nil, &jobs); err != nil {
		return fmt.Errorf("claim: %w", err)
	}
	agent.taskWait = reply.TaskWait
	if err := agent.process(ctx, jobs, systems); err != nil {
		return err
	}
	return agent.flush(ctx)
}

func (agent *service) flush(ctx context.Context) error {
	for len(agent.state.Pending) > 0 {
		next := agent.state
		pending := next.Pending[0]
		path := fmt.Sprintf("tasks/%d/progress", pending.ID)
		err := agent.request(ctx, path, pending.Result, nil)
		if err != nil && err != httpStatus(http.StatusConflict) && err != httpStatus(http.StatusNotFound) {
			return fmt.Errorf("report #%d: %w", pending.ID, err)
		}
		next.Pending = next.Pending[1:]
		if err := agent.commit(next); err != nil {
			return err
		}
	}
	return nil
}
