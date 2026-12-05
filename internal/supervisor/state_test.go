package supervisor

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"localtrees/internal/ports"
)

// seedState writes a raw procs.json so adoption tests control the records.
func seedState(t *testing.T, path string, recs map[string]record) {
	t.Helper()
	raw, err := json.Marshal(recs)
	if err != nil {
		t.Fatalf("marshal state: %v", err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatalf("seed state: %v", err)
	}
}

// requireStartToken skips on platforms without a usable process start-time
// token (adoption is Linux-only by design).
func requireStartToken(t *testing.T) {
	t.Helper()
	if _, ok := procStartTime(os.Getpid()); !ok {
		t.Skip("no process start-time token on this platform")
	}
}

func TestStateFileRecordsLiveProcs(t *testing.T) {
	m, _, dir := newManager(t)
	work := t.TempDir()
	spec := Spec{Key: "p//web", Project: "p", Service: "web", Cmd: "sleep 30", Dir: work}
	t.Cleanup(func() { _ = m.Down(spec.Key) })

	st, err := m.Up(spec)
	if err != nil {
		t.Fatalf("Up: %v", err)
	}

	path := filepath.Join(dir, "procs.json")
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat procs.json: %v", err)
	}
	if got := fi.Mode().Perm(); got != 0o600 {
		t.Fatalf("procs.json mode = %04o, want 0600", got)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read procs.json: %v", err)
	}
	var recs map[string]record
	if err := json.Unmarshal(raw, &recs); err != nil {
		t.Fatalf("unmarshal procs.json: %v", err)
	}
	rec, ok := recs[spec.Key]
	if !ok {
		t.Fatalf("procs.json has no %q: %s", spec.Key, raw)
	}
	if rec.PID != st.PID {
		t.Errorf("recorded pid = %d, want %d", rec.PID, st.PID)
	}
	if _, ok := procStartTime(st.PID); ok && rec.Start == "" {
		t.Error("recorded start token is empty")
	}
}

func TestNewAdoptsALiveProcess(t *testing.T) {
	requireStartToken(t)
	m1, _, dir := newManager(t)
	work := t.TempDir()
	spec := Spec{Key: "p//web", Project: "p", Service: "web", Cmd: "sleep 30", Dir: work}

	st, err := m1.Up(spec)
	if err != nil {
		t.Fatalf("Up: %v", err)
	}

	// m1 is abandoned without Down; m2 must adopt what it left behind.
	m2 := New(ports.New(dir), filepath.Join(dir, "logs"), filepath.Join(dir, "procs.json"))
	t.Cleanup(m2.waitBackground)
	// Registered after the wait cleanup, so it runs first and the watcher ends.
	t.Cleanup(func() { _ = syscall.Kill(-st.PID, syscall.SIGKILL) })

	var adopted *Status
	for _, s := range m2.List() {
		if s.Key == spec.Key {
			st := s
			adopted = &st
		}
	}
	if adopted == nil {
		t.Fatal("m2 did not adopt the live process")
	}
	if adopted.PID != st.PID {
		t.Fatalf("adopted pid = %d, want %d", adopted.PID, st.PID)
	}
	if adopted.State == "exited" {
		t.Fatal("adopted process is already marked exited")
	}

	if err := m2.Down(spec.Key); err != nil {
		t.Fatalf("Down: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(st.PID, 0); err != nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("adopted process %d survived Down", st.PID)
}

func TestNewDropsDeadRecords(t *testing.T) {
	cmd := exec.Command("true")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper: %v", err)
	}
	pid := cmd.Process.Pid
	_ = cmd.Wait()

	dir := t.TempDir()
	statePath := filepath.Join(dir, "procs.json")
	seedState(t, statePath, map[string]record{
		"p//web": {Key: "p//web", Project: "p", Service: "web", PID: pid, Start: "dead", Port: 23456},
	})

	m := New(ports.New(dir), filepath.Join(dir, "logs"), statePath)
	if got := m.List(); len(got) != 0 {
		t.Fatalf("adopted a dead record: %+v", got)
	}
	if recs := readState(statePath); len(recs) != 0 {
		t.Fatalf("state file was not rewritten without the dead record: %+v", recs)
	}
}

func TestNewDropsStartTimeMismatch(t *testing.T) {
	cmd := exec.Command("sleep", "30")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper: %v", err)
	}
	pid := cmd.Process.Pid
	t.Cleanup(func() {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		_ = cmd.Wait()
	})
	if _, ok := procStartTime(pid); !ok {
		t.Skip("no start time token on this platform")
	}

	dir := t.TempDir()
	statePath := filepath.Join(dir, "procs.json")
	seedState(t, statePath, map[string]record{
		"p//web": {Key: "p//web", Project: "p", Service: "web", PID: pid, Start: "0", Port: 23457},
	})

	m := New(ports.New(dir), filepath.Join(dir, "logs"), statePath)
	if got := m.List(); len(got) != 0 {
		t.Fatalf("adopted a record with a mismatched start token: %+v", got)
	}
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("a mismatched record signalled the live process %d: %v", pid, err)
	}
}

func TestAdoptedExitIsDetected(t *testing.T) {
	requireStartToken(t)
	m1, _, dir := newManager(t)
	work := t.TempDir()
	spec := Spec{Key: "p//web", Project: "p", Service: "web", Cmd: "sleep 30", Dir: work}

	st, err := m1.Up(spec)
	if err != nil {
		t.Fatalf("Up: %v", err)
	}
	t.Cleanup(func() { _ = syscall.Kill(-st.PID, syscall.SIGKILL) })

	alloc2 := ports.New(dir)
	m2 := New(alloc2, filepath.Join(dir, "logs"), filepath.Join(dir, "procs.json"))
	t.Cleanup(m2.waitBackground)
	t.Cleanup(func() { _ = m2.Down(spec.Key) })

	if err := syscall.Kill(-st.PID, syscall.SIGKILL); err != nil {
		t.Fatalf("kill adopted group: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		exited := false
		for _, s := range m2.List() {
			if s.Key == spec.Key && s.State == "exited" {
				exited = true
			}
		}
		if exited {
			p, err := alloc2.Acquire("other", st.Port)
			if err == nil && p == st.Port {
				alloc2.Release("other")
				return
			}
			alloc2.Release("other")
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("the adopted exit was not detected within 3s or the lease was not released")
}

func TestAdoptedPortStaysLeased(t *testing.T) {
	requireStartToken(t)
	m1, _, dir := newManager(t)
	work := t.TempDir()
	spec := Spec{Key: "p//web", Project: "p", Service: "web", Cmd: "sleep 30", Dir: work}

	st, err := m1.Up(spec)
	if err != nil {
		t.Fatalf("Up: %v", err)
	}
	t.Cleanup(func() { _ = syscall.Kill(-st.PID, syscall.SIGKILL) })

	alloc2 := ports.New(dir)
	m2 := New(alloc2, filepath.Join(dir, "logs"), filepath.Join(dir, "procs.json"))
	t.Cleanup(m2.waitBackground)
	t.Cleanup(func() { _ = m2.Down(spec.Key) })

	other, err := alloc2.Acquire("other", st.Port)
	if err != nil {
		t.Fatalf("Acquire other: %v", err)
	}
	t.Cleanup(func() { alloc2.Release("other") })
	if other == st.Port {
		t.Fatalf("adopted port %d was handed to another key", st.Port)
	}
}

func TestNewAdoptsSeveralRecords(t *testing.T) {
	requireStartToken(t)
	m1, _, dir := newManager(t)
	work := t.TempDir()
	keys := []string{"p//a", "p//b", "p//c"}
	pids := map[string]int{}
	for _, k := range keys {
		st, err := m1.Up(Spec{Key: k, Project: "p", Service: k, Cmd: "sleep 30", Dir: work})
		if err != nil {
			t.Fatalf("Up %s: %v", k, err)
		}
		pids[k] = st.PID
	}

	m2 := New(ports.New(dir), filepath.Join(dir, "logs"), filepath.Join(dir, "procs.json"))
	t.Cleanup(m2.waitBackground)
	t.Cleanup(func() {
		for _, pid := range pids {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}
	})

	got := map[string]int{}
	for _, st := range m2.List() {
		got[st.Key] = st.PID
	}
	for _, k := range keys {
		if got[k] != pids[k] {
			t.Fatalf("adopted %s pid = %d, want %d", k, got[k], pids[k])
		}
	}
	if err := m2.DownEverything(); err != nil {
		t.Fatalf("DownEverything: %v", err)
	}
}

func TestStateErrorTracksPersistFailure(t *testing.T) {
	ok, _, _ := newManager(t)
	if err := ok.StateError(); err != nil {
		t.Fatalf("StateError on a writable state path = %v, want nil", err)
	}

	dir := t.TempDir()
	blocked := filepath.Join(dir, "blocked")
	if err := os.WriteFile(blocked, []byte("x"), 0o600); err != nil {
		t.Fatalf("seed blocker: %v", err)
	}
	work := t.TempDir()
	m := New(ports.New(dir), filepath.Join(dir, "logs"), filepath.Join(blocked, "procs.json"))
	t.Cleanup(m.waitBackground)

	st, err := m.Up(Spec{Key: "p//web", Project: "p", Service: "web", Cmd: "sleep 30", Dir: work})
	if err != nil {
		t.Fatalf("Up: %v", err)
	}
	t.Cleanup(func() { _ = m.Down("p//web") })
	if st.PID == 0 {
		t.Fatal("no PID")
	}
	if err := m.StateError(); err == nil {
		t.Fatal("StateError = nil, want the persist failure")
	}
}

func TestDownRefusesRecycledPid(t *testing.T) {
	requireStartToken(t)
	m, alloc, _ := newManager(t)

	cmd := exec.Command("sleep", "30")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper: %v", err)
	}
	pid := cmd.Process.Pid
	t.Cleanup(func() {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		_ = cmd.Wait()
	})

	const key = "p//web"
	const port = 23456
	alloc.Adopt(key, port)
	m.mu.Lock()
	m.procs[key] = &proc{
		spec:  Spec{Key: key, Project: "p", Service: "web"},
		pid:   pid,
		port:  port,
		token: "wrong-token",
		start: time.Now(),
	}
	m.mu.Unlock()

	if err := m.Down(key); err != nil {
		t.Fatalf("Down: %v", err)
	}
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("recycled-pid guard signalled process %d: %v", pid, err)
	}

	exited := false
	for _, st := range m.List() {
		if st.Key == key && st.State == "exited" {
			exited = true
		}
	}
	if !exited {
		t.Fatal("proc was not marked exited")
	}

	got, err := alloc.Acquire("other", port)
	if err != nil {
		t.Fatalf("Acquire other: %v", err)
	}
	t.Cleanup(func() { alloc.Release("other") })
	if got != port {
		t.Fatalf("lease was not released: Acquire = %d, want %d", got, port)
	}
}

func TestDownAllRunsInParallel(t *testing.T) {
	m, _, _ := newManager(t)
	work := t.TempDir()
	keys := []string{"p//a", "p//b", "p//c"}
	children := make([]int, 0, len(keys))
	for i, k := range keys {
		dir := filepath.Join(work, strconv.Itoa(i))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if _, err := m.Up(Spec{
			Key:     k,
			Project: "p",
			Service: k,
			Cmd:     "(trap '' TERM; exec sleep 60) & echo $! > c.pid; wait",
			Dir:     dir,
		}); err != nil {
			t.Fatalf("Up %s: %v", k, err)
		}

		pid := 0
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			raw, err := os.ReadFile(filepath.Join(dir, "c.pid"))
			if err == nil && strings.TrimSpace(string(raw)) != "" {
				pid, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if pid == 0 {
			t.Fatalf("%s child pid was never observed", k)
		}
		children = append(children, pid)
	}
	t.Cleanup(func() {
		_ = m.DownEverything()
		for _, pid := range children {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}
	})

	start := time.Now()
	if err := m.DownAll("p//"); err != nil {
		t.Fatalf("DownAll: %v", err)
	}
	if elapsed := time.Since(start); elapsed >= 10*time.Second {
		t.Fatalf("DownAll took %s; keys were stopped serially", elapsed)
	}
	for _, pid := range children {
		if err := syscall.Kill(pid, 0); err == nil {
			t.Fatalf("SIGTERM-ignoring child %d survived DownAll", pid)
		}
	}
}
