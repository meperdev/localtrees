package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"localtrees/internal/client"
	"localtrees/internal/daemon"
	"localtrees/internal/mcp"
)

// startFakeDaemon serves a real unix-socket HTTP daemon for the client. The
// socket lives in a short temp dir so it stays below the 104-byte sun_path.
func startFakeDaemon(t *testing.T, handler http.Handler) *client.Client {
	t.Helper()
	dir, err := os.MkdirTemp("", "lt")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "d.sock")
	if len(sock) >= 104 {
		t.Fatalf("socket path is %d bytes, want < 104: %s", len(sock), sock)
	}
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	srv := &http.Server{Handler: handler}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = ln.Close()
	})
	return client.New(sock)
}

func TestRunTaskStartsThenPollsWithDefaultWait(t *testing.T) {
	var mu sync.Mutex
	var posts []map[string]any
	var waits []string
	cl := startFakeDaemon(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/task":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			posts = append(posts, body)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"state": "running", "job": "0123456789abcdef"})
		case r.Method == http.MethodGet && r.URL.Path == "/api/task/status":
			mu.Lock()
			waits = append(waits, r.URL.Query().Get("wait_ms"))
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"state": "done", "exit": 0, "output": "ok"})
		default:
			http.NotFound(w, r)
		}
	}))

	res := runTask(context.Background(), cl, "/tmp/worktree", mcpArgs{ID: "seed"})
	if res.IsError {
		t.Fatalf("task failed: %s", res.Text)
	}
	if !res.Untrusted {
		t.Error("task result is not marked untrusted")
	}
	var out struct {
		State string `json:"state"`
		Exit  int    `json:"exit"`
	}
	if err := json.Unmarshal([]byte(res.Text), &out); err != nil {
		t.Fatalf("decode result %q: %v", res.Text, err)
	}
	if out.State != "done" || out.Exit != 0 {
		t.Errorf("result = %+v, want done exit 0", out)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(posts) != 1 {
		t.Fatalf("POST /api/task calls = %d, want 1", len(posts))
	}
	if posts[0]["wait_ms"] != float64(0) {
		t.Errorf("start wait_ms = %v, want 0", posts[0]["wait_ms"])
	}
	if len(waits) != 1 || waits[0] != "30000" {
		t.Errorf("status waits = %v, want [30000]", waits)
	}
}

func TestRunTaskJobOnlyPolls(t *testing.T) {
	var mu sync.Mutex
	var posts int
	var waits []string
	cl := startFakeDaemon(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/task":
			mu.Lock()
			posts++
			mu.Unlock()
			http.NotFound(w, r)
		case r.Method == http.MethodGet && r.URL.Path == "/api/task/status":
			mu.Lock()
			waits = append(waits, r.URL.Query().Get("wait_ms"))
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"state": "done", "exit": 0, "output": "ok"})
		default:
			http.NotFound(w, r)
		}
	}))

	res := runTask(context.Background(), cl, "/tmp/worktree", mcpArgs{Job: "0123456789abcdef"})
	if res.IsError {
		t.Fatalf("job poll failed: %s", res.Text)
	}
	mu.Lock()
	defer mu.Unlock()
	if posts != 0 {
		t.Errorf("POST /api/task calls = %d, want 0 for a job", posts)
	}
	if len(waits) != 1 || waits[0] != "30000" {
		t.Errorf("status waits = %v, want [30000]", waits)
	}
}

func TestRunTaskCancelsJobOnContextCancel(t *testing.T) {
	const job = "0123456789abcdef"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	canceled := make(chan string, 1)
	cl := startFakeDaemon(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/task/status":
			cancel()
			<-r.Context().Done()
		case r.Method == http.MethodPost && r.URL.Path == "/api/task/cancel":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			canceled <- body["job"].(string)
			_ = json.NewEncoder(w).Encode(map[string]any{})
		default:
			http.NotFound(w, r)
		}
	}))

	res := runTask(ctx, cl, "/tmp/worktree", mcpArgs{Job: job})
	if !res.IsError {
		t.Fatalf("canceled task did not report an error: %s", res.Text)
	}
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(res.Text), &body); err != nil {
		t.Fatalf("decode %q: %v", res.Text, err)
	}
	if body.Error.Code != mcp.CodeTaskCanceled {
		t.Errorf("code = %q, want %q", body.Error.Code, mcp.CodeTaskCanceled)
	}
	select {
	case got := <-canceled:
		if got != job {
			t.Errorf("cancel job = %q, want %q", got, job)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("POST /api/task/cancel was not called")
	}
}

func TestRoutesEnvelopeHasEmptyProblemsArray(t *testing.T) {
	cl := startFakeDaemon(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/routes":
			_ = json.NewEncoder(w).Encode([]any{})
		case "/api/problems":
			_ = json.NewEncoder(w).Encode([]any{})
		default:
			http.NotFound(w, r)
		}
	}))
	h := &mcpHandler{ensure: func() (*client.Client, error) { return cl, nil }}
	res := h.handle(context.Background(), "localtrees_routes", nil)
	if res.IsError {
		t.Fatalf("routes failed: %s", res.Text)
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal([]byte(res.Text), &body); err != nil {
		t.Fatalf("decode %q: %v", res.Text, err)
	}
	if string(body["routes"]) != "[]" {
		t.Errorf("routes = %s, want []", body["routes"])
	}
	if string(body["problems"]) != "[]" {
		t.Errorf("problems = %s, want [] not null", body["problems"])
	}
}

func TestSharedCodeConstantsMatch(t *testing.T) {
	cases := []struct {
		name       string
		mcpCode    string
		clientCode string
	}{
		{"internal", mcp.CodeInternal, client.CodeInternal},
		{"task_timeout", mcp.CodeTaskTimeout, client.CodeTaskTimeout},
		{"task_canceled", mcp.CodeTaskCanceled, client.CodeTaskCanceled},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			if tt.mcpCode != tt.clientCode {
				t.Errorf("mcp %q != client %q", tt.mcpCode, tt.clientCode)
			}
		})
	}
}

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
