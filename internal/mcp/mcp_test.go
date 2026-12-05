package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"slices"
	"strings"
	"testing"
	"time"
)

// rawSession starts Serve over pipes so the tests speak newline-delimited
// JSON-RPC exactly like a stdio client does.
func rawSession(t *testing.T, h Handler) (send func(string), recv func() map[string]any) {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		_ = inW.Close()
		_ = outW.Close()
	})
	go func() {
		_ = Serve(ctx, "test", h, inR, outW)
	}()
	rd := bufio.NewReader(outR)
	send = func(s string) {
		if _, err := io.WriteString(inW, s+"\n"); err != nil {
			t.Errorf("write request: %v", err)
		}
	}
	recv = func() map[string]any {
		t.Helper()
		type result struct {
			line []byte
			err  error
		}
		ch := make(chan result, 1)
		go func() {
			line, err := rd.ReadBytes('\n')
			ch <- result{line, err}
		}()
		select {
		case r := <-ch:
			if r.err != nil {
				t.Fatalf("read response: %v", r.err)
			}
			var m map[string]any
			if err := json.Unmarshal(r.line, &m); err != nil {
				t.Fatalf("decode response %q: %v", r.line, err)
			}
			return m
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for a response")
			return nil
		}
	}
	return send, recv
}

func initialize(t *testing.T, send func(string), recv func() map[string]any, version string) map[string]any {
	t.Helper()
	send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"` + version + `","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`)
	res := recv()
	result, ok := res["result"].(map[string]any)
	if !ok {
		t.Fatalf("initialize returned no result: %+v", res)
	}
	return result
}

func TestServeNegotiatesARequestedSupportedVersion(t *testing.T) {
	send, recv := rawSession(t, func(context.Context, string, map[string]any) Result { return Result{Text: "ok"} })
	result := initialize(t, send, recv, "2025-06-18")
	if got := result["protocolVersion"]; got != "2025-06-18" {
		t.Errorf("protocolVersion = %v, want 2025-06-18", got)
	}
	info, _ := result["serverInfo"].(map[string]any)
	if info["name"] != "localtrees" || info["title"] != "LocalTrees" {
		t.Errorf("serverInfo = %+v", info)
	}
}

func TestServeAnswersAnUnknownVersionWithASupportedOne(t *testing.T) {
	send, recv := rawSession(t, func(context.Context, string, map[string]any) Result { return Result{Text: "ok"} })
	result := initialize(t, send, recv, "2099-01-01")
	got, _ := result["protocolVersion"].(string)
	if got == "2099-01-01" {
		t.Fatal("server echoed the unsupported client version")
	}
	if !slices.Contains(SupportedProtocolVersions(), got) {
		t.Errorf("negotiated %q, not in the pinned supported set %v", got, SupportedProtocolVersions())
	}
}

func TestServeCarriesEnglishInstructions(t *testing.T) {
	send, recv := rawSession(t, func(context.Context, string, map[string]any) Result { return Result{Text: "ok"} })
	result := initialize(t, send, recv, "2025-06-18")
	text, _ := result["instructions"].(string)
	if len(text) < 200 {
		t.Fatalf("instructions missing or too short: %q", text)
	}
	for _, want := range []string{"localtrees_url", "localtrees_logs", "NEVER"} {
		if !strings.Contains(text, want) {
			t.Errorf("instructions do not mention %q", want)
		}
	}
	if strings.Contains(text, "NUNCA") {
		t.Error("instructions still contain Spanish NUNCA")
	}
}
