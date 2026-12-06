// Package client is the only way the CLI and the MCP server talk to the
// daemon: a JSON HTTP client over the unix socket. No shared memory, no
// duplicated logic.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"time"

	"localtrees/internal/daemon"
	"localtrees/internal/router"
)

// Client talks to one daemon socket.
type Client struct {
	http *http.Client
}

// New builds a client bound to socketPath.
func New(socketPath string) *Client {
	dialer := &net.Dialer{Timeout: 2 * time.Second}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", socketPath)
		},
		MaxIdleConns:    2,
		IdleConnTimeout: 30 * time.Second,
	}
	return &Client{http: &http.Client{Transport: tr, Timeout: 120 * time.Second}}
}

// Health reports whether the daemon answers.
func (c *Client) Health() error {
	_, err := c.Info()
	return err
}

// Resolve returns the instance for a path. A relative path is resolved against
// the caller's cwd, never the daemon's.
func (c *Client) Resolve(path string) (daemon.Instance, error) {
	var out daemon.Instance
	abs, err := absPath(path)
	if err != nil {
		return out, err
	}
	err = c.get(context.Background(), "/api/resolve", url.Values{"path": {abs}}, &out)
	return out, err
}

// Instances returns every project at every worktree.
func (c *Client) Instances() ([]daemon.Instance, error) {
	var out []daemon.Instance
	err := c.get(context.Background(), "/api/instances", nil, &out)
	return out, err
}

// Up starts services for the instance at path and lets the daemon apply its
// default wait for health.
func (c *Client) Up(path string, services []string) (daemon.Instance, error) {
	return c.up(context.Background(), path, services, nil)
}

// UpWait starts services and waits up to wait for them to become ready.
func (c *Client) UpWait(ctx context.Context, path string, services []string, wait time.Duration) (daemon.Instance, error) {
	ms := int(wait.Milliseconds())
	return c.up(ctx, path, services, &ms)
}

// up sends the shared up request. A nil waitMS omits wait_ms so the daemon's
// default applies.
func (c *Client) up(ctx context.Context, path string, services []string, waitMS *int) (daemon.Instance, error) {
	var out daemon.Instance
	abs, err := absPath(path)
	if err != nil {
		return out, err
	}
	body := map[string]any{"path": abs, "services": services}
	if waitMS != nil {
		body["wait_ms"] = *waitMS
	}
	err = c.post(ctx, "/api/up", body, &out)
	return out, err
}

// Down stops every managed service for the instance at path and returns the
// daemon's notice, if any.
func (c *Client) Down(path string) (string, error) {
	var out struct {
		Notice string `json:"notice"`
	}
	abs, err := absPath(path)
	if err != nil {
		return "", err
	}
	err = c.post(context.Background(), "/api/down", map[string]any{"path": abs}, &out)
	return out.Notice, err
}

// DownAll stops every managed process across every project and returns how many
// were running. It is the only command that kills adopted children.
func (c *Client) DownAll() (int, error) {
	var out struct {
		Stopped int `json:"stopped"`
	}
	err := c.post(context.Background(), "/api/down-all", map[string]any{}, &out)
	return out.Stopped, err
}

// Routes returns the live route table.
func (c *Client) Routes() ([]router.Route, error) {
	var out []router.Route
	err := c.get(context.Background(), "/api/routes", nil, &out)
	return out, err
}

// Problems returns the config and route problems of the last rebuild. It is
// always a slice, never nil.
func (c *Client) Problems() ([]string, error) {
	var out []string
	if err := c.get(context.Background(), "/api/problems", nil, &out); err != nil {
		return nil, err
	}
	if out == nil {
		out = []string{}
	}
	return out, nil
}

// Logs returns the tail of one service log.
func (c *Client) Logs(path, service string, lines int) (string, error) {
	var out struct {
		Log string `json:"log"`
	}
	abs, err := absPath(path)
	if err != nil {
		return "", err
	}
	q := url.Values{"path": {abs}, "service": {service}, "lines": {strconv.Itoa(lines)}}
	err = c.get(context.Background(), "/api/logs", q, &out)
	return out.Log, err
}

func (c *Client) get(ctx context.Context, path string, q url.Values, out any) error {
	u := "http://unix" + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	res, err := c.http.Do(req)
	if err != nil {
		return err
	}
	return decode(res, out)
}

func (c *Client) post(ctx context.Context, path string, body any, out any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix"+path, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		return err
	}
	return decode(res, out)
}

func decode(res *http.Response, out any) error {
	defer res.Body.Close()
	if res.StatusCode >= 400 {
		apiErr := &APIError{Status: res.StatusCode}
		var e struct {
			Error string `json:"error"`
			Code  string `json:"code"`
		}
		if err := json.NewDecoder(res.Body).Decode(&e); err == nil {
			apiErr.Message = e.Error
			apiErr.Code = e.Code
		}
		if apiErr.Code == "" {
			apiErr.Code = CodeInternal
		}
		if apiErr.Message == "" {
			apiErr.Message = fmt.Sprintf("daemon answered %s", res.Status)
		}
		return apiErr
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(res.Body).Decode(out)
}

// Codes that the client emits and the MCP contract also names.
const (
	CodeInternal     = "internal"
	CodeTaskTimeout  = "task_timeout"
	CodeTaskCanceled = "task_canceled"
)

// APIError is a coded error answered by the daemon. Code is stable; Message is
// for humans.
type APIError struct {
	Status  int
	Code    string
	Message string
}

// Error implements error.
func (e *APIError) Error() string { return e.Message }

// TaskStart starts a declared task and waits up to wait for it to finish. The
// returned result is either final or State "running" with a Job id.
func (c *Client) TaskStart(ctx context.Context, path, id string, wait time.Duration) (daemon.TaskResult, error) {
	var out daemon.TaskResult
	abs, err := absPath(path)
	if err != nil {
		return out, err
	}
	body := map[string]any{"path": abs, "id": id, "wait_ms": wait.Milliseconds()}
	err = c.post(ctx, "/api/task", body, &out)
	return out, err
}

// absPath resolves a caller path against its own working directory. The daemon
// may run from another cwd, so it must never do the conversion.
func absPath(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	return filepath.Abs(path)
}

// TaskWait waits up to wait for a task job to finish or advance.
func (c *Client) TaskWait(ctx context.Context, job string, wait time.Duration) (daemon.TaskResult, error) {
	var out daemon.TaskResult
	q := url.Values{"job": {job}, "wait_ms": {strconv.FormatInt(wait.Milliseconds(), 10)}}
	err := c.get(ctx, "/api/task/status", q, &out)
	return out, err
}

// TaskCancel cancels a running task job and returns its final result.
func (c *Client) TaskCancel(ctx context.Context, job string) (daemon.TaskResult, error) {
	var out daemon.TaskResult
	err := c.post(ctx, "/api/task/cancel", map[string]any{"job": job}, &out)
	return out, err
}

// Task runs a declared task and blocks until it finishes, polling the job while
// the daemon reports it running. Each HTTP call is bounded below the client
// timeout; a task longer than one wait simply keeps polling.
func (c *Client) Task(path, id string) (daemon.TaskResult, error) {
	res, err := c.TaskStart(context.Background(), path, id, 60*time.Second)
	if err != nil {
		return res, err
	}
	for res.State == "running" {
		res, err = c.TaskWait(context.Background(), res.Job, 60*time.Second)
		if err != nil {
			return res, err
		}
	}
	switch res.State {
	case "timeout":
		return res, &APIError{
			Code:    CodeTaskTimeout,
			Message: fmt.Sprintf("task %q exceeded its time limit", id),
		}
	case "canceled":
		return res, &APIError{
			Code:    CodeTaskCanceled,
			Message: fmt.Sprintf("task %q was canceled", id),
		}
	}
	return res, nil
}

// Info is the daemon's identity, used to detect a daemon started with another
// config or another proxy port, and to preserve its bind on a restart.
type Info struct {
	OK        bool   `json:"ok"`
	Config    string `json:"config"`
	Port      int    `json:"port"`
	Bind      string `json:"bind"`
	PID       int    `json:"pid"`
	StartedAt string `json:"started_at"`
}

// Info reads the daemon identity.
func (c *Client) Info() (Info, error) {
	var out Info
	err := c.get(context.Background(), "/api/health", nil, &out)
	return out, err
}
