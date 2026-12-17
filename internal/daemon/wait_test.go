package daemon

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// python3OrSkip skips the test when python3 is not installed: the readiness
// tests need a real listener that answers a health check.
func python3OrSkip(t *testing.T) string {
	t.Helper()
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not on PATH")
	}
	return py
}

// newWaitDaemon writes one project with the given services block and returns a
// daemon with disposable dirs. The project dir is not a git repo on purpose.
func newWaitDaemon(t *testing.T, services string) (*Daemon, string) {
	t.Helper()
	proj := t.TempDir()
	cfg := t.TempDir()
	body := `{"name":"P","dir":"` + proj + `","services":` + services + `}`
	if err := os.WriteFile(filepath.Join(cfg, "p.json"), []byte(body), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	d := New(cfg, 80, t.TempDir())
	t.Cleanup(d.Close)
	t.Cleanup(func() { _ = d.DownAll() })
	return d, proj
}

// stateOf returns the state of one service in an instance, or "".
func stateOf(inst Instance, id string) string {
	for _, sv := range inst.Services {
		if sv.ID == id {
			return sv.State
		}
	}
	return ""
}

// UpWait must return only once the health endpoint answers, not as soon as the
// process starts.
func TestUpWaitsUntilHealthy(t *testing.T) {
	py := python3OrSkip(t)
	d, proj := newWaitDaemon(t, `[{"id":"web","cmd":"sleep 1; exec `+py+` -m http.server $PORT --bind 127.0.0.1","health":"http://127.0.0.1:{port}/"}]`)

	start := time.Now()
	inst, err := d.UpWait(proj, nil, 10*time.Second)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("UpWait: %v", err)
	}
	if elapsed < time.Second {
		t.Fatalf("UpWait returned in %s, before the health endpoint could answer", elapsed)
	}
	if got := stateOf(inst, "web"); got != "up" {
		t.Fatalf("web state = %q, want up", got)
	}
	if inst.RetryAfterMS != 0 {
		t.Errorf("retry_after_ms = %d, want none for a ready service", inst.RetryAfterMS)
	}
}

// A service still starting at the deadline comes back as starting with a retry
// hint, and UpWait never blocks past its budget.
func TestUpReturnsStartingWithRetryAfter(t *testing.T) {
	d, proj := newWaitDaemon(t, `[{"id":"web","cmd":"sleep 30","health":"http://127.0.0.1:{port}/"}]`)

	start := time.Now()
	inst, err := d.UpWait(proj, nil, time.Second)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("UpWait: %v", err)
	}
	// The budget is the wait plus the final status probe (one 700ms health
	// timeout) and a poll tick; 2s of slack keeps -race runs under load green
	// while still catching a wait that ignores its budget (sleep 30).
	if elapsed >= 3*time.Second {
		t.Fatalf("UpWait blocked %s, want < 3s for a 1s wait", elapsed)
	}
	if got := stateOf(inst, "web"); got != "starting" {
		t.Fatalf("web state = %q, want starting", got)
	}
	if inst.RetryAfterMS != 2000 {
		t.Errorf("retry_after_ms = %d, want 2000", inst.RetryAfterMS)
	}
}

// A service that dies while Up is waiting ends the wait immediately with the
// real exited state.
func TestUpStopsWaitingWhenAServiceExits(t *testing.T) {
	d, proj := newWaitDaemon(t, `[{"id":"web","cmd":"exit 3"}]`)

	start := time.Now()
	inst, err := d.UpWait(proj, nil, 10*time.Second)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("UpWait: %v", err)
	}
	if elapsed >= 3*time.Second {
		t.Fatalf("UpWait blocked %s after the service exited, want < 3s", elapsed)
	}
	if got := stateOf(inst, "web"); got != "exited" {
		t.Fatalf("web state = %q, want exited", got)
	}
	if inst.RetryAfterMS != 0 {
		t.Errorf("retry_after_ms = %d, want none for an exited service", inst.RetryAfterMS)
	}
}

// A per-service wait from config caps that service's wait even when the
// requested budget is larger.
func TestServiceWaitCapsTheWait(t *testing.T) {
	d, proj := newWaitDaemon(t, `[{"id":"web","cmd":"sleep 30","health":"http://127.0.0.1:{port}/","wait":1}]`)

	start := time.Now()
	inst, err := d.UpWait(proj, nil, 10*time.Second)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("UpWait: %v", err)
	}
	if elapsed >= 2500*time.Millisecond {
		t.Fatalf("UpWait blocked %s with a 1s service wait, want < 2.5s", elapsed)
	}
	if got := stateOf(inst, "web"); got != "starting" {
		t.Fatalf("web state = %q, want starting", got)
	}
}

// While UpWait polls, the per-instance lock must be free: a concurrent Down has
// to return promptly and end the wait instead of queueing behind it.
func TestUpDoesNotHoldTheInstanceLockWhileWaiting(t *testing.T) {
	d, proj := newWaitDaemon(t, `[{"id":"web","cmd":"sleep 30","health":"http://127.0.0.1:{port}/"}]`)

	type upOut struct {
		elapsed time.Duration
		err     error
	}
	done := make(chan upOut, 1)
	go func() {
		start := time.Now()
		_, err := d.UpWait(proj, nil, 5*time.Second)
		done <- upOut{elapsed: time.Since(start), err: err}
	}()

	time.Sleep(300 * time.Millisecond) // let UpWait enter its polling loop

	start := time.Now()
	if _, err := d.Down(proj); err != nil {
		t.Fatalf("Down during UpWait: %v", err)
	}
	if elapsed := time.Since(start); elapsed >= 7*time.Second {
		t.Fatalf("Down blocked %s behind UpWait's polling", elapsed)
	}

	select {
	case out := <-done:
		if out.err != nil {
			t.Fatalf("UpWait: %v", out.err)
		}
		if out.elapsed >= 7*time.Second {
			t.Fatalf("UpWait took %s after the service was stopped", out.elapsed)
		}
	case <-time.After(7 * time.Second):
		t.Fatal("UpWait did not return after Down")
	}
}

// Up keeps the preexisting signature and applies the default wait: a service
// that answers becomes up without the caller passing a budget.
func TestUpKeepsTheDefaultWait(t *testing.T) {
	py := python3OrSkip(t)
	d, proj := newWaitDaemon(t, `[{"id":"web","cmd":"exec `+py+` -m http.server $PORT --bind 127.0.0.1"}]`)

	inst, err := d.Up(proj, nil)
	if err != nil {
		t.Fatalf("Up: %v", err)
	}
	if got := stateOf(inst, "web"); got != "up" {
		t.Fatalf("web state = %q, want up", got)
	}
}

// POST /api/up must honour wait_ms so a caller can bound its own deadline.
func TestAPIUpHonorsWaitMS(t *testing.T) {
	d, proj := newWaitDaemon(t, `[{"id":"web","cmd":"sleep 30","health":"http://127.0.0.1:{port}/"}]`)
	srv := httptest.NewServer(d.API())
	defer srv.Close()

	body := `{"path":` + jsonString(proj) + `,"wait_ms":500}`
	start := time.Now()
	res, err := srv.Client().Post(srv.URL+"/api/up", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("POST /api/up: %v", err)
	}
	defer res.Body.Close()
	elapsed := time.Since(start)
	if elapsed >= 1500*time.Millisecond {
		t.Fatalf("/api/up blocked %s with wait_ms=500, want < 1.5s", elapsed)
	}
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", res.StatusCode)
	}
	var inst Instance
	if err := json.NewDecoder(res.Body).Decode(&inst); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got := stateOf(inst, "web"); got != "starting" {
		t.Fatalf("web state = %q, want starting", got)
	}
	if inst.RetryAfterMS != 2000 {
		t.Errorf("retry_after_ms = %d, want 2000", inst.RetryAfterMS)
	}
}

// jsonString keeps the path JSON-escaped without pulling in fmt.
func jsonString(s string) string {
	raw, _ := json.Marshal(s)
	return string(raw)
}

// A dev server that binds only ::1 (Node's default localhost binding) must
// become ready through a localhost health URL.
func TestUpWaitsForIPv6OnlyDevServer(t *testing.T) {
	py := python3OrSkip(t)
	d, proj := newWaitDaemon(t, `[{"id":"web","cmd":"exec `+py+` -m http.server $PORT --bind ::1","health":"http://localhost:{port}/"}]`)

	inst, err := d.UpWait(proj, nil, 10*time.Second)
	if err != nil {
		t.Fatalf("UpWait: %v", err)
	}
	if got := stateOf(inst, "web"); got != "up" {
		t.Fatalf("web state = %q, want up", got)
	}
}
