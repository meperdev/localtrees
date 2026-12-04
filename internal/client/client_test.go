package client

import (
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
