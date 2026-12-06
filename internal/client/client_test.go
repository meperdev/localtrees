package client

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeTaskServer serves POST /api/task with a fixed JSON body over a unix
// socket. The socket lives in a short temp dir because unix paths are limited
// to 104 bytes.
func fakeTaskServer(t *testing.T, body string) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "lt")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	sock := filepath.Join(dir, "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/task", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	return sock
}

func TestTaskReportsTimeoutAsError(t *testing.T) {
	sock := fakeTaskServer(t, `{"state":"timeout","exit":-1,"output":"partial","job":"j1"}`)
	res, err := New(sock).Task("/x", "t")
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("err = %v, want an *APIError", err)
	}
	if apiErr.Code != "task_timeout" {
		t.Errorf("code = %q, want task_timeout", apiErr.Code)
	}
	if want := `task "t" exceeded its time limit`; apiErr.Message != want {
		t.Errorf("message = %q, want %q", apiErr.Message, want)
	}
	if res.Output != "partial" {
		t.Errorf("output = %q, want partial", res.Output)
	}
}

func TestTaskReportsCancelAsError(t *testing.T) {
	sock := fakeTaskServer(t, `{"state":"canceled","exit":-1,"output":"stopped","job":"j2"}`)
	res, err := New(sock).Task("/x", "t")
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("err = %v, want an *APIError", err)
	}
	if apiErr.Code != "task_canceled" {
		t.Errorf("code = %q, want task_canceled", apiErr.Code)
	}
	if want := `task "t" was canceled`; apiErr.Message != want {
		t.Errorf("message = %q, want %q", apiErr.Message, want)
	}
	if res.Output != "stopped" {
		t.Errorf("output = %q, want stopped", res.Output)
	}
}

func TestDecodeReturnsAPIError(t *testing.T) {
	res := &http.Response{
		StatusCode: http.StatusNotFound,
		Status:     "404 Not Found",
		Body:       io.NopCloser(strings.NewReader(`{"error":"x","code":"not_in_project"}`)),
	}
	err := decode(res, nil)
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("err = %v, want an *APIError", err)
	}
	if apiErr.Code != "not_in_project" {
		t.Errorf("code = %q, want not_in_project", apiErr.Code)
	}
	if apiErr.Status != http.StatusNotFound {
		t.Errorf("status = %d, want 404", apiErr.Status)
	}
	if apiErr.Message != "x" {
		t.Errorf("message = %q, want x", apiErr.Message)
	}
}

func TestDecodeDefaultsMissingCodeToInternal(t *testing.T) {
	res := &http.Response{
		StatusCode: http.StatusInternalServerError,
		Status:     "500 Internal Server Error",
		Body:       io.NopCloser(strings.NewReader(`{"error":"boom"}`)),
	}
	err := decode(res, nil)
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("err = %v, want an *APIError", err)
	}
	if apiErr.Code != "internal" {
		t.Errorf("code = %q, want internal", apiErr.Code)
	}
	if apiErr.Message != "boom" {
		t.Errorf("message = %q, want boom", apiErr.Message)
	}
}

func TestClientSendsAbsolutePath(t *testing.T) {
	got := make(chan string, 1)
	sock := fakeResolveServer(t, func(r *http.Request) {
		got <- r.URL.Query().Get("path")
	})

	if _, err := New(sock).Resolve("relative/path"); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	want, err := filepath.Abs("relative/path")
	if err != nil {
		t.Fatal(err)
	}
	if p := <-got; p != want {
		t.Fatalf("daemon received path %q, want absolute %q", p, want)
	}
}

// fakeResolveServer serves GET /api/resolve with an empty instance and calls
// record before replying. The socket lives in a short temp dir because unix
// paths are limited to 104 bytes.
func fakeResolveServer(t *testing.T, record func(*http.Request)) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "lt")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	sock := filepath.Join(dir, "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/resolve", func(w http.ResponseWriter, r *http.Request) {
		record(r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return sock
}

func TestTaskDoneIsNotAnError(t *testing.T) {
	sock := fakeTaskServer(t, `{"state":"done","exit":3,"output":"ok","job":"j3"}`)
	res, err := New(sock).Task("/x", "t")
	if err != nil {
		t.Fatalf("err = %v, want nil for a finished task", err)
	}
	if res.Exit != 3 {
		t.Errorf("exit = %d, want 3", res.Exit)
	}
}

// fakeUpServer records the decoded POST /api/up body and answers an empty
// instance. The socket lives in a short temp dir due to the unix path limit.
func fakeUpServer(t *testing.T) (string, chan map[string]any) {
	t.Helper()
	dir, err := os.MkdirTemp("", "lt")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	sock := filepath.Join(dir, "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	bodies := make(chan map[string]any, 2)
	mux := http.NewServeMux()
	mux.HandleFunc("/api/up", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode up body: %v", err)
		}
		bodies <- body
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return sock, bodies
}

// UpWait sends its budget; Up leaves wait_ms out so the daemon default applies.
func TestUpWaitSendsWaitAndUpOmitsIt(t *testing.T) {
	sock, bodies := fakeUpServer(t)

	if _, err := New(sock).UpWait(context.Background(), "/x", []string{"web"}, 5*time.Second); err != nil {
		t.Fatalf("UpWait: %v", err)
	}
	body := <-bodies
	if got := body["wait_ms"]; got != float64(5000) {
		t.Errorf("wait_ms = %v, want 5000", got)
	}

	if _, err := New(sock).Up("/x", []string{"web"}); err != nil {
		t.Fatalf("Up: %v", err)
	}
	body = <-bodies
	if _, ok := body["wait_ms"]; ok {
		t.Errorf("Up sent wait_ms = %v, want it omitted", body["wait_ms"])
	}
}

// DownAll must call POST /api/down-all and surface the stopped count.
func TestDownAllCallsTheEndpoint(t *testing.T) {
	dir, err := os.MkdirTemp("", "lt")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	sock := filepath.Join(dir, "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan string, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("/api/down-all", func(w http.ResponseWriter, r *http.Request) {
		got <- r.Method + " " + r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"stopped":2}`))
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	n, err := New(sock).DownAll()
	if err != nil {
		t.Fatalf("DownAll: %v", err)
	}
	if n != 2 {
		t.Errorf("stopped = %d, want 2", n)
	}
	if called := <-got; called != "POST /api/down-all" {
		t.Errorf("called %q, want POST /api/down-all", called)
	}
}

// Info must decode the bind address reported by /api/health so the CLI can
// restart the daemon with the same listener.
func TestInfoDecodesBind(t *testing.T) {
	dir, err := os.MkdirTemp("", "lt")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	sock := filepath.Join(dir, "h.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"config":"/c","port":7080,"bind":"0.0.0.0","pid":9}`))
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	info, err := New(sock).Info()
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	if info.Bind != "0.0.0.0" {
		t.Fatalf("bind = %q, want 0.0.0.0", info.Bind)
	}
}

// Info must decode started_at so clients can tell a route table belongs to an
// older daemon after a restart.
func TestInfoDecodesStartedAt(t *testing.T) {
	dir, err := os.MkdirTemp("", "lt")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	sock := filepath.Join(dir, "h.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"config":"/c","port":7080,"bind":"127.0.0.1","pid":9,"started_at":"2026-12-04T10:00:00Z"}`))
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	info, err := New(sock).Info()
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	if info.StartedAt != "2026-12-04T10:00:00Z" {
		t.Fatalf("started_at = %q, want the RFC3339 start time", info.StartedAt)
	}
}
