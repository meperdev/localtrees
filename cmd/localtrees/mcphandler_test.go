package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"localtrees/internal/client"
	"localtrees/internal/daemon"
	"localtrees/internal/mcp"
)

func intPtr(v int) *int { return &v }

func TestTaskWait(t *testing.T) {
	tests := []struct {
		name string
		in   *int
		want time.Duration
	}{
		{"omitted", nil, 30 * time.Second},
		{"explicit zero", intPtr(0), 0},
		{"ten seconds", intPtr(10), 10 * time.Second},
		{"above max clamps", intPtr(99), 55 * time.Second},
		{"negative clamps to zero", intPtr(-1), 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := taskWait(tt.in); got != tt.want {
				t.Errorf("taskWait(%v) = %v, want %v", tt.in, got, tt.want)
			}
		})
	}
}

func decodeMCPError(t *testing.T, r mcp.Result) struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Next    *struct {
			Tool string `json:"tool"`
		} `json:"next"`
	} `json:"error"`
} {
	t.Helper()
	var body struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
			Next    *struct {
				Tool string `json:"tool"`
			} `json:"next"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(r.Text), &body); err != nil {
		t.Fatalf("decode error result %q: %v", r.Text, err)
	}
	return body
}

func TestMCPErrorMapsCodesToNextSteps(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		wantCode string
		wantNext string
	}{
		{"not_in_project", &client.APIError{Code: mcp.CodeNotInProject, Message: "outside"}, mcp.CodeNotInProject, "localtrees_routes"},
		{"unknown_service", &client.APIError{Code: mcp.CodeUnknownService, Message: "nope"}, mcp.CodeUnknownService, "localtrees_resolve"},
		{"unknown_task", &client.APIError{Code: mcp.CodeUnknownTask, Message: "nope"}, mcp.CodeUnknownTask, "localtrees_resolve"},
		{"service_not_running", &client.APIError{Code: mcp.CodeServiceNotRunning, Message: "down"}, mcp.CodeServiceNotRunning, "localtrees_up"},
		{"start_failed", &client.APIError{Code: mcp.CodeStartFailed, Message: "boom"}, mcp.CodeStartFailed, "localtrees_logs"},
		{"task_timeout", &client.APIError{Code: mcp.CodeTaskTimeout, Message: "slow"}, mcp.CodeTaskTimeout, ""},
		{"task_canceled", &client.APIError{Code: mcp.CodeTaskCanceled, Message: "stop"}, mcp.CodeTaskCanceled, ""},
		{"unknown_job", &client.APIError{Code: mcp.CodeUnknownJob, Message: "gone"}, mcp.CodeUnknownJob, ""},
		{"dial", errors.New("dial unix: no such file"), mcp.CodeDaemonUnavailable, "localtrees_guide"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := mcpError(tt.err)
			if !got.IsError {
				t.Fatal("mcpError did not set IsError")
			}
			body := decodeMCPError(t, got)
			if body.Error.Code != tt.wantCode {
				t.Errorf("code = %q, want %q", body.Error.Code, tt.wantCode)
			}
			if body.Error.Message == "" {
				t.Error("error message is empty")
			}
			next := ""
			if body.Error.Next != nil {
				next = body.Error.Next.Tool
			}
			if next != tt.wantNext {
				t.Errorf("next = %q, want %q", next, tt.wantNext)
			}
		})
	}
}

func TestTailBytes(t *testing.T) {
	tests := []struct {
		name      string
		in        string
		max       int
		want      string
		wantTrunc bool
	}{
		{"short", "hello", 10, "hello", false},
		{"exact", "hello", 5, "hello", false},
		{"ascii tail", "hello world", 5, "world", true},
		{"utf8 boundary", "aé", 2, "é", true},
		{"zero max keeps all", "hello", 0, "hello", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, truncated := tailBytes(tt.in, tt.max)
			if got != tt.want {
				t.Errorf("tailBytes(%q, %d) = %q, want %q", tt.in, tt.max, got, tt.want)
			}
			if truncated != tt.wantTrunc {
				t.Errorf("truncated = %v, want %v", truncated, tt.wantTrunc)
			}
		})
	}
}

func TestTruncateWithMarkerFitsInsideMax(t *testing.T) {
	short := "hello"
	if got, cut := truncateWithMarker(short, 256); cut || got != short {
		t.Errorf("short text: got %q cut=%v, want unchanged", got, cut)
	}

	long := strings.Repeat("é", 700) // 1400 bytes, multibyte
	for _, max := range []int{256, 300, 1000} {
		got, cut := truncateWithMarker(long, max)
		if !cut {
			t.Errorf("max=%d: long text was not cut", max)
		}
		if len(got) > max {
			t.Errorf("max=%d: result is %d bytes, want <= max", max, len(got))
		}
		if !strings.HasPrefix(got, "[truncated: last ") {
			t.Errorf("max=%d: missing marker: %q", max, got)
		}
		if !utf8.ValidString(got) {
			t.Errorf("max=%d: result is not valid UTF-8", max)
		}
	}
}

func TestTaskResultMapping(t *testing.T) {
	tests := []struct {
		name     string
		res      daemon.TaskResult
		max      int
		wantErr  bool
		wantCode string
		wantKey  map[string]any
	}{
		{
			name:    "running",
			res:     daemon.TaskResult{State: "running", Job: "0123456789abcdef", Output: "building"},
			max:     8192,
			wantKey: map[string]any{"state": "running", "job": "0123456789abcdef", "output": "building", "truncated": false},
		},
		{
			name:    "done success",
			res:     daemon.TaskResult{State: "done", Exit: 0, Output: "ok"},
			max:     8192,
			wantKey: map[string]any{"state": "done", "exit": float64(0), "output": "ok", "truncated": false},
		},
		{
			name:     "done failure",
			res:      daemon.TaskResult{State: "done", Exit: 3, Output: "boom"},
			max:      8192,
			wantErr:  true,
			wantCode: mcp.CodeTaskFailed,
			wantKey:  map[string]any{"exit": float64(3), "output": "boom"},
		},
		{
			name:     "timeout",
			res:      daemon.TaskResult{State: "timeout", Output: "still going"},
			max:      8192,
			wantErr:  true,
			wantCode: mcp.CodeTaskTimeout,
			wantKey:  map[string]any{"output": "still going"},
		},
		{
			name:     "canceled",
			res:      daemon.TaskResult{State: "canceled"},
			max:      8192,
			wantErr:  true,
			wantCode: mcp.CodeTaskCanceled,
		},
		{
			name:    "truncated",
			res:     daemon.TaskResult{State: "done", Output: "abcdefghij"},
			max:     4,
			wantKey: map[string]any{"state": "done", "output": "ghij", "truncated": true},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := taskResult(tt.res, tt.max)
			if got.IsError != tt.wantErr {
				t.Fatalf("IsError = %v, want %v (text %q)", got.IsError, tt.wantErr, got.Text)
			}
			if !got.Untrusted {
				t.Error("task result is not marked Untrusted")
			}
			var body map[string]any
			if err := json.Unmarshal([]byte(got.Text), &body); err != nil {
				t.Fatalf("decode %q: %v", got.Text, err)
			}
			if tt.wantErr {
				errObj, _ := body["error"].(map[string]any)
				if errObj["code"] != tt.wantCode {
					t.Errorf("code = %v, want %q", errObj["code"], tt.wantCode)
				}
				for k, want := range tt.wantKey {
					if body[k] != want {
						t.Errorf("%s = %v, want %v", k, body[k], want)
					}
				}
				return
			}
			for k, want := range tt.wantKey {
				if body[k] != want {
					t.Errorf("%s = %v, want %v", k, body[k], want)
				}
			}
		})
	}
}

// An exited requested service turns up into a coded error that names the log to
// read, carrying the instance projection for context.
func TestUpResultMapsExitedServiceToStartFailed(t *testing.T) {
	inst := daemon.Instance{
		Project: "p",
		Services: []daemon.ServiceView{
			{ID: "web", Managed: true, State: "up", URL: "http://web.p.localhost"},
			{ID: "api", Managed: true, State: "exited"},
		},
	}

	got := upResult(inst, nil)
	if !got.IsError {
		t.Fatalf("exited service did not produce an error result: %s", got.Text)
	}
	var body struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
			Next    *struct {
				Tool string         `json:"tool"`
				Args map[string]any `json:"args"`
			} `json:"next"`
		} `json:"error"`
		Instance struct {
			Project  string `json:"project"`
			Services []struct {
				ID    string `json:"id"`
				State string `json:"state"`
			} `json:"services"`
		} `json:"instance"`
	}
	if err := json.Unmarshal([]byte(got.Text), &body); err != nil {
		t.Fatalf("decode %q: %v", got.Text, err)
	}
	if body.Error.Code != mcp.CodeStartFailed {
		t.Errorf("code = %q, want %q", body.Error.Code, mcp.CodeStartFailed)
	}
	if want := "service api exited during start"; body.Error.Message != want {
		t.Errorf("message = %q, want %q", body.Error.Message, want)
	}
	if body.Error.Next == nil || body.Error.Next.Tool != "localtrees_logs" {
		t.Fatalf("next = %+v, want localtrees_logs", body.Error.Next)
	}
	if svc := body.Error.Next.Args["service"]; svc != "api" {
		t.Errorf("next args service = %v, want api", svc)
	}
	if body.Instance.Project != "p" {
		t.Errorf("instance projection missing: %+v", body.Instance)
	}

	// A service the caller did not ask for must not fail the call.
	if got := upResult(inst, []string{"web"}); got.IsError {
		t.Errorf("unrequested exited service failed the call: %s", got.Text)
	}
}

// A starting service makes the projection carry the retry hint.
func TestUpResultCarriesRetryAfter(t *testing.T) {
	inst := daemon.Instance{
		Project:      "p",
		RetryAfterMS: 2000,
		Services:     []daemon.ServiceView{{ID: "web", Managed: true, State: "starting"}},
	}
	got := upResult(inst, nil)
	if got.IsError {
		t.Fatalf("starting service returned an error: %s", got.Text)
	}
	if !strings.Contains(got.Text, `"retry_after_ms":2000`) {
		t.Errorf("projection lost retry_after_ms: %s", got.Text)
	}
}

func TestDaemonUnavailableIsEnglish(t *testing.T) {
	const original = "dial unix /run/localtrees.sock: connect: connection refused"
	got := mcpError(errors.New(original))
	if !got.IsError {
		t.Fatal("daemon failure did not set IsError")
	}
	var body struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
			Next    *struct {
				Tool string `json:"tool"`
			} `json:"next"`
		} `json:"error"`
		Detail string `json:"detail"`
	}
	if err := json.Unmarshal([]byte(got.Text), &body); err != nil {
		t.Fatalf("decode %q: %v", got.Text, err)
	}
	if body.Error.Code != mcp.CodeDaemonUnavailable {
		t.Errorf("code = %q, want %q", body.Error.Code, mcp.CodeDaemonUnavailable)
	}
	if body.Error.Message != "localtrees daemon did not respond" {
		t.Errorf("message = %q, want the English daemon message", body.Error.Message)
	}
	if body.Detail != original {
		t.Errorf("detail = %q, want %q", body.Detail, original)
	}
	if body.Error.Next == nil || body.Error.Next.Tool != "localtrees_guide" {
		t.Errorf("next = %+v, want localtrees_guide", body.Error.Next)
	}
}

func TestGuideAnswersWithoutDaemon(t *testing.T) {
	h := &mcpHandler{ensure: func() (*client.Client, error) {
		t.Error("guide must not contact the daemon")
		return nil, errors.New("no daemon")
	}}
	got := h.handle(context.Background(), "localtrees_guide", nil)
	if got.IsError {
		t.Fatalf("guide returned an error: %s", got.Text)
	}
	if !strings.Contains(got.Text, "# LocalTrees") {
		t.Errorf("guide text does not carry the brand: %q", got.Text[:min(80, len(got.Text))])
	}
}

func TestDaemonFailureMapsToGuide(t *testing.T) {
	h := &mcpHandler{ensure: func() (*client.Client, error) { return nil, errors.New("no socket") }}
	got := h.handle(context.Background(), "localtrees_status", nil)
	if !got.IsError {
		t.Fatal("status without a daemon did not fail")
	}
	body := decodeMCPError(t, got)
	if body.Error.Code != mcp.CodeDaemonUnavailable {
		t.Errorf("code = %q, want %q", body.Error.Code, mcp.CodeDaemonUnavailable)
	}
	if body.Error.Next == nil || body.Error.Next.Tool != "localtrees_guide" {
		t.Errorf("next = %+v, want localtrees_guide", body.Error.Next)
	}
}

// routes is the global view: the envelope carries the daemon identity so an
// agent can tell that a route belongs to an older daemon after a restart.
func TestRoutesEnvelopeCarriesDaemonIdentity(t *testing.T) {
	dir, err := os.MkdirTemp("", "lt")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "m.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/routes", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[{"host":"api.p.localhost","project":"p","service":"api","target":"http://127.0.0.1:3004"}]`))
	})
	mux.HandleFunc("GET /api/problems", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[]`))
	})
	mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true,"config":"/c","port":7080,"bind":"127.0.0.1","pid":4321,"started_at":"2026-12-04T10:00:00Z"}`))
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	h := &mcpHandler{ensure: func() (*client.Client, error) { return client.New(sock), nil }}
	got := h.handle(context.Background(), "localtrees_routes", map[string]any{})
	if got.IsError {
		t.Fatalf("routes returned an error: %s", got.Text)
	}
	var body struct {
		Routes []map[string]any `json:"routes"`
		Daemon struct {
			PID       int    `json:"pid"`
			Port      int    `json:"port"`
			StartedAt string `json:"started_at"`
		} `json:"daemon"`
	}
	if err := json.Unmarshal([]byte(got.Text), &body); err != nil {
		t.Fatalf("decode %q: %v", got.Text, err)
	}
	if len(body.Routes) != 1 || body.Routes[0]["target"] != nil {
		t.Errorf("routes projection = %v, want one route with no target", body.Routes)
	}
	if body.Daemon.PID != 4321 || body.Daemon.Port != 7080 || body.Daemon.StartedAt != "2026-12-04T10:00:00Z" {
		t.Errorf("daemon identity = %+v, want pid/port/started_at", body.Daemon)
	}
}

// Health is auxiliary: when it fails but routes and problems answer, the
// envelope must still carry the table with a zero daemon view, not an error.
func TestRoutesEnvelopeSurvivesHealthFailure(t *testing.T) {
	dir, err := os.MkdirTemp("", "lt")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "m.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/routes", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[{"host":"api.p.localhost","path":"/api","project":"p","service":"api","target":"http://127.0.0.1:3004"}]`))
	})
	mux.HandleFunc("GET /api/problems", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`["path web.p.localhost/api → api is not running"]`))
	})
	mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	h := &mcpHandler{ensure: func() (*client.Client, error) { return client.New(sock), nil }}
	got := h.handle(context.Background(), "localtrees_routes", map[string]any{})
	if got.IsError {
		t.Fatalf("routes failed when only health is broken: %s", got.Text)
	}
	var body struct {
		Routes   []map[string]any `json:"routes"`
		Problems []string         `json:"problems"`
		Daemon   struct {
			PID       int    `json:"pid"`
			Port      int    `json:"port"`
			StartedAt string `json:"started_at"`
		} `json:"daemon"`
	}
	if err := json.Unmarshal([]byte(got.Text), &body); err != nil {
		t.Fatalf("decode %q: %v", got.Text, err)
	}
	if len(body.Routes) != 1 || body.Routes[0]["host"] != "api.p.localhost" {
		t.Errorf("routes = %v, want the live table", body.Routes)
	}
	if len(body.Problems) != 1 {
		t.Errorf("problems = %v, want the rebuild problem", body.Problems)
	}
	if body.Daemon.PID != 0 || body.Daemon.Port != 0 || body.Daemon.StartedAt != "" {
		t.Errorf("daemon view = %+v, want the zero identity when health fails", body.Daemon)
	}
}
