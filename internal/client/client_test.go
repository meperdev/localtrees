package client

import (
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
	if err == nil || !strings.Contains(err.Error(), "tiempo límite") {
		t.Fatalf("err = %v, want a timeout error", err)
	}
	if res.Output != "partial" {
		t.Errorf("output = %q, want partial", res.Output)
	}
}

func TestTaskReportsCancelAsError(t *testing.T) {
	sock := fakeTaskServer(t, `{"state":"canceled","exit":-1,"output":"stopped","job":"j2"}`)
	res, err := New(sock).Task("/x", "t")
	if err == nil || !strings.Contains(err.Error(), "cancelada") {
		t.Fatalf("err = %v, want a canceled error", err)
	}
	if res.Output != "stopped" {
		t.Errorf("output = %q, want stopped", res.Output)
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
