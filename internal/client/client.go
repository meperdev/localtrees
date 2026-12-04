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

// Resolve returns the instance for a path.
func (c *Client) Resolve(path string) (daemon.Instance, error) {
	var out daemon.Instance
	err := c.get("/api/resolve", url.Values{"path": {path}}, &out)
	return out, err
}

// Instances returns every project at every worktree.
func (c *Client) Instances() ([]daemon.Instance, error) {
	var out []daemon.Instance
	err := c.get("/api/instances", nil, &out)
	return out, err
}

// Up starts services for the instance at path.
func (c *Client) Up(path string, services []string) (daemon.Instance, error) {
	var out daemon.Instance
	err := c.post("/api/up", map[string]any{"path": path, "services": services}, &out)
	return out, err
}

// Down stops every managed service for the instance at path and returns the
// daemon's notice, if any.
func (c *Client) Down(path string) (string, error) {
	var out struct {
		Notice string `json:"notice"`
	}
	err := c.post("/api/down", map[string]any{"path": path}, &out)
	return out.Notice, err
}

// Routes returns the live route table.
func (c *Client) Routes() ([]router.Route, error) {
	var out []router.Route
	err := c.get("/api/routes", nil, &out)
	return out, err
}

// Logs returns the tail of one service log.
func (c *Client) Logs(path, service string, lines int) (string, error) {
	var out struct {
		Log string `json:"log"`
	}
	q := url.Values{"path": {path}, "service": {service}, "lines": {strconv.Itoa(lines)}}
	err := c.get("/api/logs", q, &out)
	return out.Log, err
}

func (c *Client) get(path string, q url.Values, out any) error {
	u := "http://unix" + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	res, err := c.http.Get(u)
	if err != nil {
		return err
	}
	return decode(res, out)
}

func (c *Client) post(path string, body any, out any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	res, err := c.http.Post("http://unix"+path, "application/json", bytes.NewReader(raw))
	if err != nil {
		return err
	}
	return decode(res, out)
}

func decode(res *http.Response, out any) error {
	defer res.Body.Close()
	if res.StatusCode >= 400 {
		var e struct {
			Error string `json:"error"`
		}
		if err := json.NewDecoder(res.Body).Decode(&e); err == nil && e.Error != "" {
			return fmt.Errorf("%s", e.Error)
		}
		return fmt.Errorf("daemon respondió %s", res.Status)
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(res.Body).Decode(out)
}

// Task runs a declared task and returns its output. Tasks can legitimately
// take minutes (migrations, seeds), so this call gets its own timeout.
func (c *Client) Task(path, id string) (daemon.TaskResult, error) {
	slow := &Client{http: &http.Client{Transport: c.http.Transport, Timeout: 15 * time.Minute}}
	var out daemon.TaskResult
	err := slow.post("/api/task", map[string]any{"path": path, "id": id}, &out)
	return out, err
}

// Info is the daemon's identity, used to detect a daemon started with another
// config or another proxy port.
type Info struct {
	OK     bool   `json:"ok"`
	Config string `json:"config"`
	Port   int    `json:"port"`
	PID    int    `json:"pid"`
}

// Info reads the daemon identity.
func (c *Client) Info() (Info, error) {
	var out Info
	err := c.get("/api/health", nil, &out)
	return out, err
}
