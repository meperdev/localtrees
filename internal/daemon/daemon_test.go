package daemon

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Regression: the proxy used to capture the route table at construction time,
// so every route added later returned 404 while the API happily reported it.
func TestHandlerSeesRoutesBuiltAfterConstruction(t *testing.T) {
	cfg := t.TempDir()
	err := os.WriteFile(filepath.Join(cfg, "p.json"), []byte(`{
		"name": "P",
		"dir": "/tmp/p",
		"services": [{"id": "web", "url": "http://127.0.0.1:1", "open": true}]
	}`), 0o644)
	if err != nil {
		t.Fatal(err)
	}

	d := New(cfg, 80, t.TempDir())
	handler := d.Handler() // obtained before any route existed

	if err := d.Rebuild(); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}

	srv := httptest.NewServer(handler)
	defer srv.Close()

	req, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
	req.Host = "p.localhost"

	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	defer res.Body.Close()

	// The backend is dead on purpose: 502 proves the route exists. 404 would
	// mean the handler never saw the rebuilt table.
	if res.StatusCode == http.StatusNotFound {
		t.Fatal("handler returned 404 for a route built after construction")
	}
	if res.StatusCode != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", res.StatusCode)
	}
}

func TestResolveRejectsUnknownPath(t *testing.T) {
	cfg := t.TempDir()
	d := New(cfg, 80, t.TempDir())
	if _, err := d.Resolve(t.TempDir()); err == nil {
		t.Fatal("expected an error for a path outside every declared project")
	}
}

func TestRunTaskReturnsOutputAndExitCode(t *testing.T) {
	proj := t.TempDir()
	cfg := t.TempDir()
	body := `{
		"name": "P",
		"dir": "` + proj + `",
		"services": [],
		"tasks": [
			{"id": "hello", "cmd": "echo hola; exit 3"},
			{"id": "sub", "dir": "nested", "cmd": "pwd"}
		]
	}`
	if err := os.WriteFile(filepath.Join(cfg, "p.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(proj, "nested"), 0o755); err != nil {
		t.Fatal(err)
	}

	d := New(cfg, 80, t.TempDir())

	res, err := d.RunTask(proj, "hello", 10*time.Second)
	if err != nil {
		t.Fatalf("RunTask: %v", err)
	}
	if res.Exit != 3 {
		t.Errorf("exit = %d, want 3", res.Exit)
	}
	if !strings.Contains(res.Output, "hola") {
		t.Errorf("output = %q, missing the command output", res.Output)
	}

	sub, err := d.RunTask(proj, "sub", 10*time.Second)
	if err != nil {
		t.Fatalf("RunTask sub: %v", err)
	}
	if !strings.Contains(sub.Output, "nested") {
		t.Errorf("task dir ignored: %q", sub.Output)
	}

	if _, err := d.RunTask(proj, "nope", time.Second); err == nil {
		t.Fatal("expected an error for an unknown task")
	}
}
