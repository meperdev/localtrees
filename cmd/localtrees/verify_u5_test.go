package main

import (
	"encoding/json"
	"strings"
	"testing"

	"localtrees/internal/client"
	"localtrees/internal/daemon"
	"localtrees/internal/mcp"
)

func TestVerifyTaskTruncationIncludesDaemonFlag(t *testing.T) {
	res := taskResult(daemon.TaskResult{
		State:     "done",
		Output:    strings.Repeat("x", 65536),
		Truncated: true,
	}, 65536)
	if res.IsError {
		t.Fatalf("successful task reported an error: %s", res.Text)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(res.Text), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body["truncated"] != true {
		t.Errorf("truncated = %v, want true when the daemon truncated", body["truncated"])
	}
}

func TestVerifyNextStepMapping(t *testing.T) {
	tests := []struct {
		code string
		want string
	}{
		{mcp.CodeNotInProject, "localtrees_routes"},
		{mcp.CodeUnknownService, "localtrees_resolve"},
		{mcp.CodeUnknownTask, "localtrees_resolve"},
		{mcp.CodeServiceNotRunning, "localtrees_up"},
		{mcp.CodeStartFailed, "localtrees_logs"},
	}
	for _, tt := range tests {
		got := mcpError(&client.APIError{Code: tt.code, Message: "x"})
		body := decodeMCPError(t, got)
		next := ""
		if body.Error.Next != nil {
			next = body.Error.Next.Tool
		}
		if next != tt.want {
			t.Errorf("%s: next = %q, want %q", tt.code, next, tt.want)
		}
	}
}
