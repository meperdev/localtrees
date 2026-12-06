package mcp

import (
	"context"
	"encoding/json"
	"testing"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestVerifyInvalidArgsReturnCodedEnvelope keeps schema validation errors inside
// our coded envelope instead of leaking the SDK's prose.
func TestVerifyInvalidArgsReturnCodedEnvelope(t *testing.T) {
	calls := 0
	cs := newTestSession(t, func(context.Context, string, map[string]any) Result {
		calls++
		return Result{Text: "handler"}
	})
	res, err := cs.CallTool(context.Background(), &sdkmcp.CallToolParams{
		Name:      "localtrees_logs",
		Arguments: map[string]any{"service": "web", "bogus": true},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if !res.IsError {
		t.Fatal("invalid arguments did not produce an error result")
	}
	if calls != 0 {
		t.Fatalf("handler was called %d times, want 0", calls)
	}
	text := res.Content[0].(*sdkmcp.TextContent).Text
	var body struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(text), &body); err != nil {
		t.Fatalf("validation error is not JSON: %q", text)
	}
	if body.Error.Code != CodeInvalidArguments {
		t.Errorf("code = %q, want %q (text %q)", body.Error.Code, CodeInvalidArguments, text)
	}
	if body.Error.Message == "" {
		t.Error("error message is empty")
	}
}
