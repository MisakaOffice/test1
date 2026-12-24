package agent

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
)

type Client struct {
	baseURL string
	token   string
	http    *http.Client
}

type responseStatus int

var errConnection = errors.New("management server connection failed")

func (status responseStatus) Error() string {
	return fmt.Sprintf("server returned HTTP %d", int(status))
}

func NewClient(baseURL string) *Client {
	return &Client{
		baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		http: &http.Client{
			Timeout:       10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

func trustedServer(raw string) bool {
	endpoint, err := url.Parse(raw)
	if err != nil || endpoint.Hostname() == "" || endpoint.User != nil || strings.ContainsAny(raw, "?#") {
		return false
	}
	host := endpoint.Hostname()
	return endpoint.Scheme == "https" || endpoint.Scheme == "http" && (strings.EqualFold(host, "localhost") || net.ParseIP(host).IsLoopback())
}

func (c *Client) SetToken(token string) {
	c.token = token
}

func (c *Client) Register(ctx context.Context, input RegisterRequest) (RegisterResponse, error) {
	var output RegisterResponse
	if err := c.post(ctx, "/api/agent/register", input, &output); err != nil {
		return RegisterResponse{}, err
	}
	if output.TerminalID <= 0 || !validToken(output.Token) {
		return RegisterResponse{}, fmt.Errorf("registration requires terminal_id and terminal_token")
	}
	c.token = output.Token
	return output, nil
}

func (c *Client) Heartbeat(ctx context.Context, input HeartbeatRequest) error {
	return c.post(ctx, "/api/agent/heartbeat", input, nil)
}

func (c *Client) Tasks(ctx context.Context) ([]Task, error) {
	boot, err := bootID()
	if err != nil {
		return nil, err
	}
	return c.tasks(ctx, boot, false)
}

func (c *Client) tasks(ctx context.Context, boot string, wait bool) ([]Task, error) {
	var tasks []Task
	path := c.baseURL + "/api/agent/tasks?boot_id=" + url.QueryEscape(boot)
	if wait {
		path += "&wait=1"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, errors.New("invalid task endpoint")
	}
	if err := c.do(req, &tasks); err != nil {
		return nil, err
	}
	if len(tasks) > 256 {
		return nil, errors.New("task batch too large")
	}
	return tasks, nil
}

func (c *Client) ReportProgress(ctx context.Context, taskID int64, input TaskProgressRequest) error {
	return c.post(ctx, fmt.Sprintf("/api/agent/tasks/%d/progress", taskID), input, nil)
}

func (c *Client) post(ctx context.Context, path string, input any, output any) error {
	body, err := json.Marshal(input)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return errors.New("invalid agent endpoint")
	}
	req.Header.Set("Content-Type", "application/json")
	return c.do(req, output)
}

func (c *Client) do(req *http.Request, output any) error {
	if !trustedServer(c.baseURL) {
		return errors.New("server_url requires HTTPS or loopback HTTP")
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	res, err := c.http.Do(req)
	if err != nil {
		if req.Context().Err() != nil {
			return req.Context().Err()
		}
		return errConnection
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return responseStatus(res.StatusCode)
	}
	const limit = 1 << 20
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil || len(data) > limit {
		return errors.New("invalid server response size")
	}
	if output != nil && len(bytes.TrimSpace(data)) > 0 && json.Unmarshal(data, output) != nil {
		return errors.New("invalid server response")
	}
	return nil
}
