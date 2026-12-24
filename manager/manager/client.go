package manager

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"clouddesktop/shared/fleet"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

type Client struct {
	closed chan struct{}
	URL    string
	token  string
	http   *http.Client
}

func (client *Client) Done() <-chan struct{} { return client.closed }

func New(address, token string) (*Client, error) {
	base, err := url.Parse(strings.TrimSpace(address))
	if err != nil || base.Hostname() == "" || base.User != nil || base.RawQuery != "" || base.Fragment != "" || strings.Trim(base.Path, "/") != "" || strings.TrimSpace(token) == "" {
		return nil, errors.New("需要有效的服务地址和令牌")
	}
	if base.Scheme != "https" && !(base.Scheme == "http" && (net.ParseIP(base.Hostname()).IsLoopback() || base.Hostname() == "localhost")) {
		return nil, errors.New("非本机连接必须使用 HTTPS")
	}
	return &Client{URL: strings.TrimRight(base.String(), "/"), token: strings.TrimSpace(token), http: &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

func (client *Client) request(ctx context.Context, path string, input, output any) error {
	method := http.MethodGet
	var body io.Reader
	if input != nil {
		data, err := json.Marshal(input)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
		method = http.MethodPost
	}
	req, err := http.NewRequestWithContext(ctx, method, client.URL+"/api/manage/"+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+client.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(data)))
	}
	if output == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(output)
}

func (client *Client) Snapshot(ctx context.Context) (fleet.Snapshot, error) {
	var snapshot fleet.Snapshot
	err := client.request(ctx, "snapshot", nil, &snapshot)
	return snapshot, err
}

func (client *Client) Approve(ctx context.Context, ids []string) error {
	return client.request(ctx, "join/approve", ids, nil)
}

func (client *Client) DeploymentPin(ctx context.Context) (string, error) {
	var pin string
	err := client.request(ctx, "join/pin", nil, &pin)
	return pin, err
}

func (client *Client) CompleteDeployment(ctx context.Context, pin, mac, digest string) error {
	return client.request(ctx, "join/deployed", deployPass{Pin: pin, MAC: mac, Digest: digest}, nil)
}

func (client *Client) Dispatch(ctx context.Context, cmd fleet.Command) error {
	return client.request(ctx, "dispatch", cmd, nil)
}

func (client *Client) PlanLAN(ctx context.Context, request fleet.LANRequest) (fleet.LANPlan, error) {
	var result fleet.LANPlan
	err := client.request(ctx, "lan/plan", request, &result)
	return result, err
}

func (client *Client) PrepareLAN(ctx context.Context, request fleet.LANRequest) (fleet.LANPlan, error) {
	var result fleet.LANPlan
	err := client.request(ctx, "lan/prepare", request, &result)
	return result, err
}
func (client *Client) Edit(ctx context.Context, edit fleet.Edit) error {
	return client.request(ctx, "edit", edit, nil)
}

func (client *Client) Pair(ctx context.Context, request fleet.PairRequest) (fleet.PairCode, error) {
	var code fleet.PairCode
	err := client.request(ctx, "pair", request, &code)
	return code, err
}

func (client *Client) Revoke(ctx context.Context, request fleet.PairRequest) error {
	return client.request(ctx, "revoke", request, nil)
}

func (client *Client) Resolve(ctx context.Context, job int64, action string) error {
	return client.request(ctx, "resolve", map[string]any{"job": job, "action": action}, nil)
}

func (client *Client) Watch(ctx context.Context, receive func(fleet.Snapshot)) error {
	transport := *client.http
	transport.Timeout = 0
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(client.URL, "http")+"/api/manage/watch", &websocket.DialOptions{HTTPClient: &transport, HTTPHeader: http.Header{"Authorization": {"Bearer " + client.token}}})
	if err != nil {
		return err
	}
	defer conn.CloseNow()
	conn.SetReadLimit(32 << 20)
	for {
		var state fleet.Snapshot
		if err := wsjson.Read(ctx, conn, &state); err != nil {
			return err
		}
		receive(state)
	}
}
