package daemon

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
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
	t.Cleanup(d.Close)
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
	t.Cleanup(d.Close)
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
	t.Cleanup(d.Close)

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

// newServiceDaemon writes one project with a single long-running command and
// returns a daemon whose runtime dir is disposable. The project dir is not a
// git repo on purpose: Resolve must match it as a plain declared directory.
func newServiceDaemon(t *testing.T) (*Daemon, string, string) {
	t.Helper()
	proj := t.TempDir()
	cfg := t.TempDir()
	runtime := t.TempDir()
	body := `{"name":"P","dir":"` + proj + `","services":[{"id":"web","cmd":"sleep 30"}]}`
	if err := os.WriteFile(filepath.Join(cfg, "p.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	d := New(cfg, 80, runtime) // 80 is just a value; nothing binds it here
	t.Cleanup(d.Close)
	return d, proj, runtime
}

// Concurrent Up calls for the same instance must start one process: the
// per-instance lock serializes them and the supervisor key lock sees the first.
func TestUpConcurrentSameInstanceStartsOneProcess(t *testing.T) {
	d, proj, runtime := newServiceDaemon(t)
	t.Cleanup(func() { _, _ = d.Down(proj) })

	const n = 8
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			// A short wait keeps this serialization test fast; the default
			// wait path is covered by wait_test.go.
			_, errs[i] = d.UpWait(proj, nil, 0)
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("Up %d: %v", i, err)
		}
	}

	raw, err := os.ReadFile(filepath.Join(runtime, "logs", "p__web.log"))
	if err != nil {
		t.Fatalf("read web log: %v", err)
	}
	if got := strings.Count(string(raw), "=== localtrees"); got != 1 {
		t.Fatalf("web log banner count = %d, want exactly 1", got)
	}
}

// Up, Down and Rebuild for one instance must be free of data races and must
// never return an error under -race.
func TestConcurrentRebuildAndUpDownIsRaceFree(t *testing.T) {
	d, proj, _ := newServiceDaemon(t)
	t.Cleanup(func() { _, _ = d.Down(proj) })

	const rounds = 5
	var wg sync.WaitGroup
	errCh := make(chan error, rounds*3)
	for i := 0; i < rounds; i++ {
		wg.Add(3)
		go func() {
			defer wg.Done()
			if _, err := d.UpWait(proj, nil, 0); err != nil {
				errCh <- err
			}
		}()
		go func() {
			defer wg.Done()
			if _, err := d.Down(proj); err != nil {
				errCh <- err
			}
		}()
		go func() {
			defer wg.Done()
			if err := d.Rebuild(); err != nil {
				errCh <- err
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent operation failed: %v", err)
	}
}

// POST /api/down-all must stop every project's processes, not only one.
func TestAPIDownAllStopsEverything(t *testing.T) {
	projA := t.TempDir()
	projB := t.TempDir()
	cfg := t.TempDir()
	runtime := t.TempDir()
	for _, p := range []struct{ file, name, dir string }{
		{"a.json", "A", projA},
		{"b.json", "B", projB},
	} {
		body := `{"name":"` + p.name + `","dir":"` + p.dir + `","services":[{"id":"web","cmd":"sleep 30"}]}`
		if err := os.WriteFile(filepath.Join(cfg, p.file), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	d := New(cfg, 80, runtime)
	t.Cleanup(d.Close)
	t.Cleanup(func() { _ = d.DownAll() })

	if _, err := d.UpWait(projA, nil, 0); err != nil {
		t.Fatalf("Up A: %v", err)
	}
	if _, err := d.UpWait(projB, nil, 0); err != nil {
		t.Fatalf("Up B: %v", err)
	}

	srv := httptest.NewServer(d.API())
	defer srv.Close()

	res, err := srv.Client().Post(srv.URL+"/api/down-all", "application/json", nil)
	if err != nil {
		t.Fatalf("POST down-all: %v", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", res.StatusCode)
	}
	var out struct {
		Stopped int `json:"stopped"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.Stopped != 2 {
		t.Errorf("stopped = %d, want 2", out.Stopped)
	}

	for _, st := range d.mgr.List() {
		if st.State != "exited" {
			t.Errorf("%s = %s after down-all, want exited", st.Key, st.State)
		}
	}
}

// /api/health must report the bind address so a client restarting the daemon
// can preserve it instead of falling back to the default loopback.
func TestHealthReportsBind(t *testing.T) {
	d := New(t.TempDir(), 80, t.TempDir())
	t.Cleanup(d.Close)
	d.SetBind("0.0.0.0")

	srv := httptest.NewServer(d.API())
	defer srv.Close()

	res, err := srv.Client().Get(srv.URL + "/api/health")
	if err != nil {
		t.Fatalf("GET health: %v", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", res.StatusCode)
	}
	var out struct {
		Bind string `json:"bind"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.Bind != "0.0.0.0" {
		t.Fatalf("bind = %q, want 0.0.0.0", out.Bind)
	}
}

// /api/health carries the daemon start time so clients can detect stale URLs
// after a restart.
func TestHealthReportsStartedAt(t *testing.T) {
	d := New(t.TempDir(), 7080, t.TempDir())
	t.Cleanup(d.Close)

	srv := httptest.NewServer(d.API())
	defer srv.Close()

	res, err := srv.Client().Get(srv.URL + "/api/health")
	if err != nil {
		t.Fatalf("GET health: %v", err)
	}
	defer res.Body.Close()
	var out struct {
		StartedAt string `json:"started_at"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	started, err := time.Parse(time.RFC3339, out.StartedAt)
	if err != nil {
		t.Fatalf("started_at %q is not RFC3339: %v", out.StartedAt, err)
	}
	if age := time.Since(started); age < -time.Minute || age > time.Minute {
		t.Fatalf("started_at = %s, age %v; want the daemon's own start", out.StartedAt, age)
	}
}
