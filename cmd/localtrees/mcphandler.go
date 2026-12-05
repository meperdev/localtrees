package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"syscall"
	"time"
	"unicode/utf8"

	"localtrees/internal/client"
	"localtrees/internal/daemon"
	"localtrees/internal/mcp"
)

// cmdMCP runs the MCP server over stdio. The signal-aware context lets the SDK
// cancel an in-flight tool call, which the task handler turns into a job
// cancellation instead of leaving work behind.
func cmdMCP(args []string) error {
	fs := flag.NewFlagSet("mcp", flag.ExitOnError)
	var c common
	addCommon(fs, &c)
	if err := fs.Parse(args); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return mcp.Serve(ctx, version, newMCPHandler(&c), os.Stdin, os.Stdout)
}

// mcpHandler is the boundary between the MCP contract and the daemon client.
// ensure is injectable so the static guide path is testable without a daemon.
type mcpHandler struct {
	ensure func() (*client.Client, error)
}

func newMCPHandler(c *common) mcp.Handler {
	h := &mcpHandler{ensure: func() (*client.Client, error) { return ensureDaemon(c) }}
	return h.handle
}

type mcpArgs struct {
	Path     string   `json:"path"`
	Service  string   `json:"service"`
	Services []string `json:"services"`
	Lines    int      `json:"lines"`
	MaxBytes int      `json:"max_bytes"`
	ID       string   `json:"id"`
	Job      string   `json:"job"`
	Wait     *int     `json:"wait"`
}

// upWait resolves the up wait budget. nil means the argument was omitted and
// the shared default applies; an explicit value is honoured and clamped to the
// schema range.
func upWait(p *int) time.Duration {
	if p == nil {
		return mcp.DefaultUpWaitSeconds * time.Second
	}
	v := *p
	if v < 0 {
		v = 0
	}
	if v > mcp.MaxWaitSeconds {
		v = mcp.MaxWaitSeconds
	}
	return time.Duration(v) * time.Second
}

// taskWait resolves the task's wait budget. nil means the argument was omitted
// and the shared default applies; an explicit value is honoured and clamped to
// the schema range.
func taskWait(p *int) time.Duration {
	if p == nil {
		return mcp.DefaultWaitSeconds * time.Second
	}
	v := *p
	if v < 0 {
		v = 0
	}
	if v > mcp.MaxWaitSeconds {
		v = mcp.MaxWaitSeconds
	}
	return time.Duration(v) * time.Second
}

// handle executes one tool call. The guide is answered before touching the
// daemon: a broken setup must still be diagnosable from the agent.
func (h *mcpHandler) handle(ctx context.Context, tool string, raw map[string]any) mcp.Result {
	if tool == "localtrees_guide" {
		return mcp.Result{Text: mcp.Guide}
	}

	cl, err := h.ensure()
	if err != nil {
		return daemonUnavailable(err)
	}

	var a mcpArgs
	if err := decodeArgs(raw, &a); err != nil {
		return mcp.ErrorResult(mcp.CodeInvalidArguments, err.Error(), nil, nil)
	}
	path := a.Path
	if path == "" {
		wd, err := os.Getwd()
		if err != nil {
			return mcp.ErrorResult(mcp.CodeInternal, err.Error(), nil, nil)
		}
		path = wd
	}

	switch tool {
	case "localtrees_resolve":
		inst, err := cl.Resolve(path)
		if err != nil {
			return mcpError(err)
		}
		return jsonResult(instanceView(inst, true))

	case "localtrees_status":
		inst, err := cl.Resolve(path)
		if err != nil {
			return mcpError(err)
		}
		return jsonResult(instanceView(inst, false))

	case "localtrees_url":
		inst, err := cl.Resolve(path)
		if err != nil {
			return mcpError(err)
		}
		if a.Service == "" {
			if inst.URL == "" {
				return mcp.ErrorResult(mcp.CodeNoURL, inst.Project+" has no URL", &mcp.Next{Tool: "localtrees_up"}, nil)
			}
			return mcp.Result{Text: inst.URL}
		}
		for _, sv := range inst.Services {
			if sv.ID != a.Service {
				continue
			}
			if sv.URL == "" {
				return mcp.ErrorResult(mcp.CodeNoURL, a.Service+" has no URL",
					&mcp.Next{Tool: "localtrees_up", Args: map[string]any{"services": []string{a.Service}}}, nil)
			}
			return mcp.Result{Text: sv.URL}
		}
		return mcp.ErrorResult(mcp.CodeUnknownService, fmt.Sprintf("service %q does not exist", a.Service),
			&mcp.Next{Tool: "localtrees_resolve"}, nil)

	case "localtrees_up":
		inst, err := cl.UpWait(ctx, path, a.Services, upWait(a.Wait))
		if err != nil {
			return mcpError(err)
		}
		return upResult(inst, a.Services)

	case "localtrees_down":
		notice, err := cl.Down(path)
		if err != nil {
			return mcpError(err)
		}
		if notice != "" {
			return mcp.Result{Text: "stopped. " + notice}
		}
		return mcp.Result{Text: "stopped"}

	case "localtrees_logs":
		if a.Service == "" {
			return mcp.ErrorResult(mcp.CodeInvalidArguments, "service is required", nil, nil)
		}
		lines := a.Lines
		if lines <= 0 {
			lines = mcp.DefaultLogLines
		}
		maxBytes := a.MaxBytes
		if maxBytes <= 0 {
			maxBytes = mcp.DefaultMaxBytes
		}
		text, err := cl.Logs(path, a.Service, lines)
		if err != nil {
			return mcpError(err)
		}
		text, _ = truncateWithMarker(text, maxBytes)
		return mcp.Result{Text: text, Untrusted: true}

	case "localtrees_task":
		return runTask(ctx, cl, path, a)

	case "localtrees_routes":
		routes, err := cl.Routes()
		if err != nil {
			return mcpError(err)
		}
		problems, err := cl.Problems()
		if err != nil {
			return mcpError(err)
		}
		if problems == nil {
			problems = []string{}
		}
		// The identity is auxiliary to the route table: a daemon that answers
		// routes but not health still returns its routes instead of an error.
		info, _ := cl.Info()
		return jsonResult(struct {
			Routes   []mcpRoute `json:"routes"`
			Problems []string   `json:"problems"`
			Daemon   mcpDaemon  `json:"daemon"`
		}{routesView(routes), problems, daemonView(info)})
	}

	return mcp.ErrorResult(mcp.CodeInternal, "unknown tool: "+tool, nil, nil)
}

func runTask(ctx context.Context, cl *client.Client, path string, a mcpArgs) mcp.Result {
	maxBytes := a.MaxBytes
	if maxBytes <= 0 {
		maxBytes = mcp.DefaultMaxBytes
	}
	wait := taskWait(a.Wait)

	var (
		job string
		res daemon.TaskResult
		err error
	)
	switch {
	case a.ID != "":
		res, err = cl.TaskStart(ctx, path, a.ID, 0)
		if err == nil && res.State == "running" && res.Job != "" {
			job = res.Job
			res, err = cl.TaskWait(ctx, job, wait)
		}
	case a.Job != "":
		job = a.Job
		res, err = cl.TaskWait(ctx, job, wait)
	default:
		return mcp.ErrorResult(mcp.CodeInvalidArguments, "exactly one of id or job is required", nil, nil)
	}

	if err != nil {
		if errors.Is(err, context.Canceled) || ctx.Err() != nil {
			if job != "" {
				_, _ = cl.TaskCancel(context.WithoutCancel(ctx), job)
			}
			return mcp.Result{Text: mcp.ErrorResult(mcp.CodeTaskCanceled, "task canceled", nil, nil).Text, IsError: true, Untrusted: true}
		}
		return mcpError(err)
	}
	return taskResult(res, maxBytes)
}

// upResult maps a started instance to the MCP envelope. A requested service
// that exited during the start is an error that points at its log; anything
// else is the normal projection, retry hint included when it is set.
func upResult(inst daemon.Instance, only []string) mcp.Result {
	if id := exitedService(inst, only); id != "" {
		return mcp.ErrorResult(mcp.CodeStartFailed, "service "+id+" exited during start",
			&mcp.Next{Tool: "localtrees_logs", Args: map[string]any{"service": id}},
			map[string]any{"instance": instanceView(inst, true)})
	}
	return jsonResult(instanceView(inst, true))
}

// exitedService returns the first exited service the caller asked for, or "".
// An empty only list means every service was requested.
func exitedService(inst daemon.Instance, only []string) string {
	for _, sv := range inst.Services {
		if sv.State != "exited" {
			continue
		}
		if len(only) > 0 && !slices.Contains(only, sv.ID) {
			continue
		}
		return sv.ID
	}
	return ""
}

// mcpError is the pure mapping from a client error to the coded MCP envelope.
func mcpError(err error) mcp.Result {
	var apiErr *client.APIError
	if errors.As(err, &apiErr) {
		return mcp.ErrorResult(apiErr.Code, apiErr.Message, nextForCode(apiErr.Code), nil)
	}
	return daemonUnavailable(err)
}

func nextForCode(code string) *mcp.Next {
	switch code {
	case mcp.CodeNotInProject:
		return &mcp.Next{Tool: "localtrees_routes"}
	case mcp.CodeUnknownService, mcp.CodeUnknownTask:
		return &mcp.Next{Tool: "localtrees_resolve"}
	case mcp.CodeServiceNotRunning:
		return &mcp.Next{Tool: "localtrees_up"}
	case mcp.CodeStartFailed:
		return &mcp.Next{Tool: "localtrees_logs"}
	default:
		return nil
	}
}

// taskResult maps a daemon task result to the MCP envelope. Every task result
// carries untrusted provenance because it contains program output.
func taskResult(r daemon.TaskResult, max int) mcp.Result {
	tail, cut := tailBytes(r.Output, max)
	truncated := cut || r.Truncated
	switch r.State {
	case "running":
		return untrustedJSON(map[string]any{
			"state": "running", "job": r.Job, "output": tail, "truncated": truncated,
		})
	case "timeout":
		res := mcp.ErrorResult(mcp.CodeTaskTimeout, "task timed out", nil, map[string]any{
			"output": tail, "truncated": truncated,
		})
		res.Untrusted = true
		return res
	case "canceled":
		res := mcp.ErrorResult(mcp.CodeTaskCanceled, "task canceled", nil, nil)
		res.Untrusted = true
		return res
	}
	if r.Exit != 0 {
		res := mcp.ErrorResult(mcp.CodeTaskFailed, fmt.Sprintf("task exited %d", r.Exit), nil, map[string]any{
			"exit": r.Exit, "output": tail, "truncated": truncated,
		})
		res.Untrusted = true
		return res
	}
	return untrustedJSON(map[string]any{
		"state": "done", "exit": 0, "output": tail, "truncated": truncated,
	})
}

func untrustedJSON(v any) mcp.Result {
	text, err := encodeCompact(v)
	if err != nil {
		return mcp.Result{Text: mcp.ErrorResult(mcp.CodeInternal, err.Error(), nil, nil).Text, IsError: true, Untrusted: true}
	}
	return mcp.Result{Text: text, Untrusted: true}
}

func jsonResult(v any) mcp.Result {
	text, err := encodeCompact(v)
	if err != nil {
		return mcp.ErrorResult(mcp.CodeInternal, err.Error(), nil, nil)
	}
	return mcp.Result{Text: text}
}

func decodeArgs(raw map[string]any, out any) error {
	if raw == nil {
		return nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

// tailBytes keeps the last max bytes of s at a UTF-8 boundary and reports
// whether it cut anything.
func tailBytes(s string, max int) (string, bool) {
	if max <= 0 || len(s) <= max {
		return s, false
	}
	start := len(s) - max
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	return s[start:], true
}

// truncateWithMarker keeps the last bytes of s and prepends a truncation marker,
// reserving room for that marker so the total stays within max. It cuts at a
// UTF-8 boundary through tailBytes.
func truncateWithMarker(s string, max int) (string, bool) {
	if max <= 0 || len(s) <= max {
		return s, false
	}
	keep := max
	for {
		var tail string
		if keep > 0 {
			tail, _ = tailBytes(s, keep)
		}
		marker := fmt.Sprintf("[truncated: last %d bytes]\n", len(tail))
		total := len(marker) + len(tail)
		if total <= max {
			return marker + tail, true
		}
		if keep == 0 {
			// max is smaller than the marker itself: return a plain tail.
			tail, _ := tailBytes(s, max)
			return tail, true
		}
		keep -= total - max
		if keep < 0 {
			keep = 0
		}
	}
}

// daemonUnavailable is the English daemon failure envelope. The underlying
// error is preserved in the top-level detail field.
func daemonUnavailable(err error) mcp.Result {
	return mcp.ErrorResult(mcp.CodeDaemonUnavailable, "localtrees daemon did not respond",
		&mcp.Next{Tool: "localtrees_guide"}, map[string]any{"detail": err.Error()})
}
