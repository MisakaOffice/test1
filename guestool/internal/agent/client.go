package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

type Client struct {
	baseURL string
	token   string
	http    *http.Client
}

func NewClient(baseURL string) *Client {
	return &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
		http: &http.Client{
			Timeout: 10 * time.Second,
		},
	}
}

func (c *Client) SetToken(token string) {
	c.token = token
}

func (c *Client) Register(input RegisterRequest) (RegisterResponse, error) {
	var output RegisterResponse
	if err := c.post("/api/agent/register", input, &output); err != nil {
		return RegisterResponse{}, err
	}
	c.token = output.Token
	return output, nil
}

func (c *Client) Heartbeat(input HeartbeatRequest) error {
	return c.post("/api/agent/heartbeat", input, nil)
}

func (c *Client) Tasks() ([]Task, error) {
	req, err := http.NewRequest(http.MethodGet, c.baseURL+"/api/agent/tasks", nil)
	if err != nil {
		return nil, err
	}
	c.authorize(req)
	res, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		return nil, fmt.Errorf("server returned %s", res.Status)
	}
	var tasks []Task
	if err := json.NewDecoder(res.Body).Decode(&tasks); err != nil {
		return nil, err
	}
	return tasks, nil
}

func (c *Client) ReportProgress(taskID int64, input TaskProgressRequest) error {
	return c.post(fmt.Sprintf("/api/agent/tasks/%d/progress", taskID), input, nil)
}

func (c *Client) RequestCloudOSEntry(task Task) (CloudOSEntryRequest, error) {
	payload, err := DecodeDiskTaskPayload(task)
	if err != nil {
		return CloudOSEntryRequest{}, err
	}
	return CloudOSEntryRequest{
		TaskID:         task.ID,
		TaskType:       task.Type,
		DiskTask:       payload,
		RebootRequired: true,
	}, nil
}

func (c *Client) ReportCloudOSEntryRequest(task Task) error {
	if _, err := c.RequestCloudOSEntry(task); err != nil {
		return err
	}
	return c.ReportProgress(task.ID, TaskProgressRequest{
		Status:   "running",
		Progress: 10,
		Stage:    "requesting_cloudos",
		Message:  fmt.Sprintf("requesting CloudOS for %s", task.Type),
	})
}

func (c *Client) post(path string, input any, output any) error {
	body, err := json.Marshal(input)
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodPost, c.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	c.authorize(req)
	res, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		return fmt.Errorf("server returned %s", res.Status)
	}
	if output == nil {
		return nil
	}
	return json.NewDecoder(res.Body).Decode(output)
}

func (c *Client) authorize(req *http.Request) {
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
}
