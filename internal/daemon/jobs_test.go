package daemon

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

type taskSpec struct {
	ID  string `json:"id"`
	Cmd string `json:"cmd"`
}

// newTaskDaemon writes one project (a plain temp dir, not a git repo) with the
// given declared tasks and returns a daemon with a disposable runtime dir.
func newTaskDaemon(t *testing.T, tasks ...taskSpec) (*Daemon, string) {
	t.Helper()
	proj := t.TempDir()
	cfg := t.TempDir()
	raw, err := json.Marshal(map[string]any{
		"name":     "P",
		"dir":      proj,
		"services": []any{},
		"tasks":    tasks,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg, "p.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	d := New(cfg, 80, t.TempDir())
	t.Cleanup(d.Close)
	return d, proj
}

func readPID(t *testing.T, path string) int {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read pid file %s: %v", path, err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatalf("parse pid %q: %v", raw, err)
	}
	return pid
}

// waitGone blocks until pid is gone or the deadline passes.
func waitGone(t *testing.T, pid int, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		err := signalProcess(pid, syscall.Signal(0))
		if errors.Is(err, syscall.ESRCH) || errors.Is(err, os.ErrProcessDone) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("process %d is still alive after %s: %v", pid, within, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestTaskOutputIsBoundedToTheTail(t *testing.T) {
	d, proj := newTaskDaemon(t, taskSpec{
		ID:  "big",
		Cmd: "head -c 200000 /dev/zero | tr '\\0' a; printf '\\nEND\\n'",
	})

	job, err := d.StartTask(proj, "big", 30*time.Second)
	if err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	res, err := d.WaitTask(job, 10*time.Second)
	if err != nil {
		t.Fatalf("WaitTask: %v", err)
	}
	if res.State != "done" {
		t.Fatalf("state = %q, want done", res.State)
	}
	if len(res.Output) > taskOutputLimit {
		t.Errorf("output length = %d, want <= %d", len(res.Output), taskOutputLimit)
	}
	if !res.Truncated {
		t.Error("truncated = false, want true")
	}
	if !strings.HasSuffix(strings.TrimRight(res.Output, "\n"), "END") {
		t.Errorf("output does not end with END: %q", tailPreview(res.Output))
	}
	if res.Exit != 0 {
		t.Errorf("exit = %d, want 0", res.Exit)
	}
}

func tailPreview(s string) string {
	if len(s) <= 80 {
		return s
	}
	return "..." + s[len(s)-80:]
}

func TestTaskTimeoutKillsTheWholeGroup(t *testing.T) {
	d, proj := newTaskDaemon(t, taskSpec{
		ID:  "stuck",
		Cmd: "(trap '' TERM; exec sleep 60) & echo $! > child.pid; sleep 60",
	})

	job, err := d.StartTask(proj, "stuck", time.Second)
	if err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	res, err := d.WaitTask(job, 10*time.Second)
	if err != nil {
		t.Fatalf("WaitTask: %v", err)
	}
	if res.State != "timeout" {
		t.Fatalf("state = %q, want timeout", res.State)
	}

	childPID := readPID(t, filepath.Join(proj, "child.pid"))
	t.Cleanup(func() { _ = signalProcess(childPID, syscall.SIGKILL) })
	waitGone(t, childPID, 3*time.Second)
}

func TestBackgroundChildDoesNotHangTheTask(t *testing.T) {
	d, proj := newTaskDaemon(t, taskSpec{
		ID:  "bg",
		Cmd: "echo hi; sleep 60 & echo $! > bg.pid",
	})

	start := time.Now()
	res, err := d.RunTask(proj, "bg", 10*time.Second)
	if err != nil {
		t.Fatalf("RunTask: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("RunTask took %s, want <= 5s", elapsed)
	}
	if !strings.Contains(res.Output, "hi") {
		t.Errorf("output = %q, missing hi", res.Output)
	}
	if res.Exit != 0 {
		t.Errorf("exit = %d, want 0", res.Exit)
	}

	if pid, err := readPIDValue(filepath.Join(proj, "bg.pid")); err == nil {
		t.Cleanup(func() { _ = signalProcess(pid, syscall.SIGKILL) })
	}
}

func readPIDValue(path string) (int, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(string(raw)))
}

// signalProcess goes through os.Process so this file compiles on every
// platform; the tests themselves only run on unix.
func signalProcess(pid int, sig syscall.Signal) error {
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return p.Signal(sig)
}

func TestRunningTaskReturnsAJobAndCompletesLater(t *testing.T) {
	d, proj := newTaskDaemon(t, taskSpec{
		ID:  "slow",
		Cmd: "sleep 1; echo done",
	})

	job, err := d.StartTask(proj, "slow", 30*time.Second)
	if err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	early, err := d.WaitTask(job, 100*time.Millisecond)
	if err != nil {
		t.Fatalf("WaitTask(early): %v", err)
	}
	if early.State != "running" {
		t.Fatalf("early state = %q, want running", early.State)
	}
	if early.Job == "" {
		t.Error("early job id is empty")
	}

	final, err := d.WaitTask(job, 5*time.Second)
	if err != nil {
		t.Fatalf("WaitTask(final): %v", err)
	}
	if final.State != "done" {
		t.Fatalf("final state = %q, want done", final.State)
	}
	if !strings.Contains(final.Output, "done") {
		t.Errorf("output = %q, missing done", final.Output)
	}
}

func TestSameTaskWhileRunningReusesTheJob(t *testing.T) {
	d, proj := newTaskDaemon(t, taskSpec{
		ID:  "twice",
		Cmd: "sleep 2",
	})

	first, err := d.StartTask(proj, "twice", 30*time.Second)
	if err != nil {
		t.Fatalf("StartTask first: %v", err)
	}
	second, err := d.StartTask(proj, "twice", 30*time.Second)
	if err != nil {
		t.Fatalf("StartTask second: %v", err)
	}
	if first != second {
		t.Fatalf("job ids differ: %q vs %q", first, second)
	}
	if _, err := d.CancelTask(first); err != nil {
		t.Fatalf("CancelTask: %v", err)
	}
}

func TestCancelTaskStopsIt(t *testing.T) {
	d, proj := newTaskDaemon(t, taskSpec{
		ID:  "cancel",
		Cmd: "sleep 30",
	})

	job, err := d.StartTask(proj, "cancel", 30*time.Second)
	if err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	res, err := d.CancelTask(job)
	if err != nil {
		t.Fatalf("CancelTask: %v", err)
	}
	if res.State != "canceled" {
		t.Fatalf("state = %q, want canceled", res.State)
	}
}

func TestTaskAPIReturnsRunningWithWait(t *testing.T) {
	d, proj := newTaskDaemon(t, taskSpec{
		ID:  "slow",
		Cmd: "sleep 1; echo ok",
	})
	srv := httptest.NewServer(d.API())
	defer srv.Close()

	body, err := json.Marshal(map[string]any{"path": proj, "id": "slow", "wait_ms": 100})
	if err != nil {
		t.Fatal(err)
	}
	res, err := srv.Client().Post(srv.URL+"/api/task", "application/json", strings.NewReader(string(body)))
	if err != nil {
		t.Fatalf("POST /api/task: %v", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("POST status = %d, want 200", res.StatusCode)
	}
	var started TaskResult
	if err := json.NewDecoder(res.Body).Decode(&started); err != nil {
		t.Fatalf("decode start: %v", err)
	}
	if started.State != "running" {
		t.Fatalf("start state = %q, want running", started.State)
	}
	if started.Job == "" {
		t.Fatal("start job id is empty")
	}

	status, err := srv.Client().Get(srv.URL + "/api/task/status?job=" + started.Job + "&wait_ms=5000")
	if err != nil {
		t.Fatalf("GET /api/task/status: %v", err)
	}
	defer status.Body.Close()
	if status.StatusCode != http.StatusOK {
		t.Fatalf("status code = %d, want 200", status.StatusCode)
	}
	var final TaskResult
	if err := json.NewDecoder(status.Body).Decode(&final); err != nil {
		t.Fatalf("decode final: %v", err)
	}
	if final.State != "done" {
		t.Fatalf("final state = %q, want done", final.State)
	}
	if !strings.Contains(final.Output, "ok") {
		t.Errorf("output = %q, missing ok", final.Output)
	}
}
