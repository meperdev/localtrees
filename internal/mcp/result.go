package mcp

import (
	"context"
	"encoding/json"
)

// Result is one tool answer, independent of the transport and of the daemon.
type Result struct {
	// Text is the text content returned to the model.
	Text string
	// IsError marks a tool error the model must read and correct.
	IsError bool
	// Untrusted marks output produced by a supervised program (logs, tasks).
	Untrusted bool
}

// Handler executes one tool call. The server passes the decoded arguments as a
// map and never touches the daemon itself.
type Handler func(ctx context.Context, tool string, args map[string]any) Result

// Next is the coded error's follow-up call. An agent chains it instead of
// guessing the next tool.
type Next struct {
	Tool string         `json:"tool"`
	Args map[string]any `json:"args,omitempty"`
}

// The closed set of MCP error codes. They mirror the daemon's codes where the
// error comes from the daemon and add the MCP-only ones.
const (
	CodeDaemonUnavailable = "daemon_unavailable"
	CodeInvalidArguments  = "invalid_arguments"
	CodeInvalidPath       = "invalid_path"
	CodeConfigInvalid     = "config_invalid"
	CodeNotInProject      = "not_in_project"
	CodeAmbiguousProject  = "ambiguous_project"
	CodeUnknownService    = "unknown_service"
	CodeServiceNotRunning = "service_not_running"
	CodeUnknownTask       = "unknown_task"
	CodeUnknownJob        = "unknown_job"
	CodeStartFailed       = "start_failed"
	CodeNoURL             = "no_url"
	CodeTaskFailed        = "task_failed"
	CodeTaskTimeout       = "task_timeout"
	CodeTaskCanceled      = "task_canceled"
	CodeInternal          = "internal"
)

// ErrorResult builds the JSON error envelope:
//
//	{"error":{"code":...,"message":...,"next":{...}}, ...extra fields}
//
// The next step is omitted when next is nil. It always sets IsError.
func ErrorResult(code, message string, next *Next, extra map[string]any) Result {
	payload := make(map[string]any, len(extra)+1)
	for k, v := range extra {
		payload[k] = v
	}
	errObj := map[string]any{"code": code, "message": message}
	if next != nil {
		errObj["next"] = next
	}
	payload["error"] = errObj
	raw, err := json.Marshal(payload)
	if err != nil {
		// json.Marshal only fails on unsupported values; keep the contract
		// parseable even then.
		raw = []byte(`{"error":{"code":"internal","message":"could not encode error"}}`)
	}
	return Result{Text: string(raw), IsError: true}
}
