//go:build unix

package supervisor

import (
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"localtrees/internal/ports"
)

func newManager(t *testing.T) (*Manager, *ports.Allocator, string) {
	t.Helper()
	dir := t.TempDir()
	alloc := ports.New(dir)
	m := New(alloc, filepath.Join(dir, "logs"), filepath.Join(dir, "procs.json"))
	// Registered before each test's own cleanups, so it runs after Down/kill but
	// before t.TempDir removes the directory.
	t.Cleanup(m.Wait)
	return m, alloc, dir
}

func TestUpIsIdempotentAndSubstitutesPort(t *testing.T) {
	m, _, _ := newManager(t)
	work := t.TempDir()
	out := filepath.Join(work, "port.txt")

	spec := Spec{
		Key:     "meperpos//web",
		Project: "meperpos",
		Service: "web",
		Cmd:     "echo \"$PORT\" > port.txt; sleep 30",
		Dir:     work,
	}
	t.Cleanup(func() { _ = m.Down(spec.Key) })

	first, err := m.Up(spec)
	if err != nil {
		t.Fatalf("Up: %v", err)
	}
	if first.Port == 0 {
		t.Fatal("no port assigned")
	}

	second, err := m.Up(spec)
	if err != nil {
		t.Fatalf("second Up: %v", err)
	}
	if second.PID != first.PID {
		t.Fatalf("second Up started a new process: %d -> %d", first.PID, second.PID)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		raw, err := os.ReadFile(out)
		if err == nil && strings.TrimSpace(string(raw)) != "" {
			got := strings.TrimSpace(string(raw))
			if got != strconv.Itoa(first.Port) {
				t.Fatalf("child saw PORT=%s, want %d", got, first.Port)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the child never wrote its PORT")
}

func TestDownKillsTheProcessGroup(t *testing.T) {
	m, _, _ := newManager(t)
	work := t.TempDir()

	spec := Spec{
		Key:     "p//api",
		Project: "p",
		Service: "api",
		Cmd:     "sleep 60",
		Dir:     work,
	}
	t.Cleanup(func() { _ = m.Down(spec.Key) })

	st, err := m.Up(spec)
	if err != nil {
		t.Fatalf("Up: %v", err)
	}
	if st.PID == 0 {
		t.Fatal("no PID")
	}

	if err := m.Down("p//api"); err != nil {
		t.Fatalf("Down: %v", err)
	}

	if err := syscall.Kill(st.PID, 0); err == nil {
		t.Fatalf("process %d survived Down", st.PID)
	}

	statuses := m.List()
	if len(statuses) != 1 || statuses[0].State != "exited" {
		t.Fatalf("states = %+v, want one exited", statuses)
	}
}

func TestDownAllMatchesOnlyItsPrefix(t *testing.T) {
	m, _, _ := newManager(t)
	work := t.TempDir()
	t.Cleanup(func() {
		_ = m.Down("p//a")
		_ = m.Down("p/fix//a")
	})

	if _, err := m.Up(Spec{Key: "p//a", Project: "p", Service: "a", Cmd: "sleep 60", Dir: work}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Up(Spec{Key: "p/fix//a", Project: "p", Worktree: "fix", Service: "a", Cmd: "sleep 60", Dir: work}); err != nil {
		t.Fatal(err)
	}

	if err := m.DownAll("p//"); err != nil {
		t.Fatal(err)
	}

	for _, st := range m.List() {
		switch st.Key {
		case "p//a":
			if st.State != "exited" {
				t.Errorf("%s = %s, want exited", st.Key, st.State)
			}
		case "p/fix//a":
			if st.State == "exited" {
				t.Errorf("%s was killed by a foreign prefix", st.Key)
			}
		}
	}
}

func TestUpFailsOnMissingWorkdir(t *testing.T) {
	m, _, _ := newManager(t)
	t.Cleanup(func() { _ = m.Down("p//x") })
	_, err := m.Up(Spec{Key: "p//x", Cmd: "true", Dir: filepath.Join(t.TempDir(), "nope")})
	if err == nil {
		t.Fatal("expected an error for a missing working directory")
	}
}

func TestDeclaredPortWinsWhenFree(t *testing.T) {
	m, _, _ := newManager(t)
	work := t.TempDir()
	t.Cleanup(func() { _ = m.Down("p//web") })

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	pref := ln.Addr().(*net.TCPAddr).Port
	ln.Close()

	st, err := m.Up(Spec{Key: "p//web", Service: "web", Cmd: "sleep 20", Dir: work, Port: pref})
	if err != nil {
		t.Fatalf("Up: %v", err)
	}
	if st.Port != pref {
		t.Fatalf("port = %d, want the declared %d", st.Port, pref)
	}
}

// Two concurrent Up calls for the same key must start exactly one process and
// both report its PID. Without per-key serialization both pass the "already
// running?" check and start their own copies.
func TestUpConcurrentSameKeyStartsOneProcess(t *testing.T) {
	m, _, _ := newManager(t)
	work := t.TempDir()
	spec := Spec{Key: "p//web", Project: "p", Service: "web", Cmd: "sleep 30", Dir: work}
	t.Cleanup(func() { _ = m.Down(spec.Key) })

	const n = 10
	var wg sync.WaitGroup
	pids := make([]int, n)
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			st, err := m.Up(spec)
			pids[i], errs[i] = st.PID, err
		}()
	}
	wg.Wait()

	want := 0
	for i := 0; i < n; i++ {
		if errs[i] != nil {
			t.Fatalf("Up %d: %v", i, errs[i])
		}
		if pids[i] == 0 {
			t.Fatalf("Up %d returned no PID", i)
		}
		if want == 0 {
			want = pids[i]
			continue
		}
		if pids[i] != want {
			t.Fatalf("concurrent Up started a second process: %d != %d", pids[i], want)
		}
	}

	logPath, ok := m.LogPath(spec.Key)
	if !ok {
		t.Fatal("no log path for the key")
	}
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	if got := strings.Count(string(raw), "=== localtrees"); got != 1 {
		t.Fatalf("log banner count = %d, want exactly 1", got)
	}
}

// Down must stop members that outlive the group leader, not only the leader.
func TestDownStopsSurvivingGroupMembers(t *testing.T) {
	m, _, _ := newManager(t)
	work := t.TempDir()
	spec := Spec{
		Key:     "p//bg",
		Project: "p",
		Service: "bg",
		Cmd:     "(trap '' TERM; exec sleep 60) & echo $! > child.pid; exit 0",
		Dir:     work,
	}
	if _, err := m.Up(spec); err != nil {
		t.Fatalf("Up: %v", err)
	}

	pidFile := filepath.Join(work, "child.pid")
	child := 0
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		exited := false
		for _, st := range m.List() {
			if st.Key == spec.Key && st.State == "exited" {
				exited = true
			}
		}
		raw, err := os.ReadFile(pidFile)
		if exited && err == nil && strings.TrimSpace(string(raw)) != "" {
			child, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if child == 0 {
		t.Fatal("child pid was never observed after the leader exited")
	}
	t.Cleanup(func() { _ = syscall.Kill(child, syscall.SIGKILL) })

	if err := m.Down(spec.Key); err != nil {
		t.Fatalf("Down: %v", err)
	}

	deadline = time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(child, 0); err == syscall.ESRCH {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("SIGTERM-ignoring grandchild %d survived Down", child)
}

// List must not run health probes under the manager lock. Three services whose
// health endpoint hangs past the 700ms client timeout take ~2.1s serially but
// ~0.7s in parallel; while they probe, Up of another key must not block.
func TestListProbesOutsideLockAndInParallel(t *testing.T) {
	m, _, _ := newManager(t)
	work := t.TempDir()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(2 * time.Second)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	for i := 0; i < 3; i++ {
		id := "s" + strconv.Itoa(i)
		k := "p//" + id
		if _, err := m.Up(Spec{
			Key:       k,
			Project:   "p",
			Service:   id,
			Cmd:       "sleep 30",
			Dir:       work,
			HealthURL: srv.URL,
		}); err != nil {
			t.Fatalf("Up %s: %v", id, err)
		}
	}
	t.Cleanup(func() { _ = m.DownAll("p//") })

	start := time.Now()
	if got := len(m.List()); got != 3 {
		t.Fatalf("List returned %d statuses, want 3", got)
	}
	if elapsed := time.Since(start); elapsed >= 1500*time.Millisecond {
		t.Fatalf("List took %s; health probes ran under the lock or serially", elapsed)
	}

	done := make(chan struct{})
	go func() {
		_ = m.List()
		close(done)
	}()
	time.Sleep(100 * time.Millisecond) // let the running List enter its probes

	start = time.Now()
	if _, err := m.Up(Spec{Key: "p//other", Project: "p", Service: "other", Cmd: "sleep 30", Dir: work}); err != nil {
		t.Fatalf("Up while List runs: %v", err)
	}
	if elapsed := time.Since(start); elapsed >= 500*time.Millisecond {
		t.Fatalf("Up blocked behind a running List for %s", elapsed)
	}
	<-done
	t.Cleanup(func() { _ = m.Down("p//other") })
}

// Statuses is the targeted counterpart of List: it probes only the requested
// keys, outside the lock and in parallel. A slow service outside the request is
// never probed, and the request's own probes do not run one after another.
func TestStatusesProbesOnlyRequestedKeys(t *testing.T) {
	m, _, _ := newManager(t)
	work := t.TempDir()

	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(time.Second)
		w.WriteHeader(http.StatusOK)
	}))
	defer slow.Close()
	var otherHits int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&otherHits, 1)
		w.WriteHeader(http.StatusOK)
	}))
	defer other.Close()

	keys := []string{"p//s0", "p//s1", "p//s2"}
	for _, k := range keys {
		if _, err := m.Up(Spec{Key: k, Project: "p", Service: "s", Cmd: "sleep 30", Dir: work, HealthURL: slow.URL}); err != nil {
			t.Fatalf("Up %s: %v", k, err)
		}
	}
	if _, err := m.Up(Spec{Key: "p//other", Project: "p", Service: "other", Cmd: "sleep 30", Dir: work, HealthURL: other.URL}); err != nil {
		t.Fatalf("Up other: %v", err)
	}
	t.Cleanup(func() { _ = m.DownAll("p//") })

	before := atomic.LoadInt32(&otherHits)
	start := time.Now()
	got := m.Statuses(keys)
	elapsed := time.Since(start)

	if len(got) != len(keys) {
		t.Fatalf("Statuses returned %d statuses, want %d", len(got), len(keys))
	}
	seen := make(map[string]bool, len(got))
	for _, st := range got {
		seen[st.Key] = true
	}
	for _, k := range keys {
		if !seen[k] {
			t.Errorf("Statuses omitted requested key %s", k)
		}
	}
	if atomic.LoadInt32(&otherHits) != before {
		t.Fatal("Statuses probed a key outside the request")
	}
	if elapsed >= 1500*time.Millisecond {
		t.Fatalf("Statuses took %s; probes ran serially", elapsed)
	}
}

func TestListIsSortedByKey(t *testing.T) {
	m, _, _ := newManager(t)
	work := t.TempDir()
	for _, k := range []string{"p//c", "p//a", "p//b"} {
		if _, err := m.Up(Spec{Key: k, Project: "p", Cmd: "sleep 30", Dir: work}); err != nil {
			t.Fatalf("Up %s: %v", k, err)
		}
	}
	t.Cleanup(func() { _ = m.DownAll("p//") })

	got := make([]string, 0)
	for _, st := range m.List() {
		got = append(got, st.Key)
	}
	want := []string{"p//a", "p//b", "p//c"}
	if !slices.Equal(got, want) {
		t.Fatalf("List keys = %v, want sorted %v", got, want)
	}
}

// After Down then Up, the old proc's Wait goroutine must not free the new
// proc's lease. This race is timing-dependent, so the assertion is a guard
// rather than a deterministic reproduction.
func TestDownThenUpKeepsTheNewLease(t *testing.T) {
	m, alloc, _ := newManager(t)
	work := t.TempDir()
	spec := Spec{Key: "p//lease", Project: "p", Service: "lease", Cmd: "sleep 30", Dir: work}
	t.Cleanup(func() { _ = m.Down(spec.Key) })

	if _, err := m.Up(spec); err != nil {
		t.Fatalf("first Up: %v", err)
	}
	if err := m.Down(spec.Key); err != nil {
		t.Fatalf("Down: %v", err)
	}
	second, err := m.Up(spec)
	if err != nil {
		t.Fatalf("second Up: %v", err)
	}

	time.Sleep(300 * time.Millisecond) // let a stale Wait/Release run

	lease, ok := alloc.Lease(spec.Key)
	if !ok {
		t.Fatal("no lease after Down then Up: the old goroutine freed the new lease")
	}
	if lease != second.Port {
		t.Fatalf("lease = %d, want the second port %d", lease, second.Port)
	}
	// Lease reads the sticky map, which Release never clears. The live lease is
	// only observable through Acquire: another key must not get the live port.
	other, err := alloc.Acquire("p//other", second.Port)
	if err != nil {
		t.Fatalf("Acquire other: %v", err)
	}
	t.Cleanup(func() { alloc.Release("p//other") })
	if other == second.Port {
		t.Fatalf("port %d was handed to another key while the second Up still holds it", other)
	}
}

// A stale exit observation must never free the lease of a newer proc for the
// same key. Many Down→Up cycles exercise the Wait goroutine racing with the
// next Up; the check and the Release happen under the key lock.
func TestDownUpCyclesKeepTheLatestLease(t *testing.T) {
	m, alloc, _ := newManager(t)
	work := t.TempDir()
	spec := Spec{Key: "p//web", Project: "p", Service: "web", Cmd: "sleep 30", Dir: work}
	t.Cleanup(func() { _ = m.Down(spec.Key) })

	var last Status
	for i := 0; i < 40; i++ {
		if err := m.Down(spec.Key); err != nil {
			t.Fatalf("cycle %d Down: %v", i, err)
		}
		st, err := m.Up(spec)
		if err != nil {
			t.Fatalf("cycle %d Up: %v", i, err)
		}
		last = st
	}

	// Another key asking for the latest proc's port must move: if a stale
	// goroutine released that lease, this returns the port.
	other, err := alloc.Acquire("other", last.Port)
	if err != nil {
		t.Fatalf("Acquire other: %v", err)
	}
	t.Cleanup(func() { alloc.Release("other") })
	if other == last.Port {
		t.Fatalf("port %d of the latest proc was released by a stale goroutine", last.Port)
	}
}

// A health URL makes a service ready only for a 2xx or 3xx answer. A 4xx or
// 5xx means the server is answering but the app is not ready yet.
func TestHealthyRequires2xxOr3xx(t *testing.T) {
	tests := []struct {
		name   string
		status int
		want   bool
	}{
		{"no content", http.StatusNoContent, true},
		{"redirect", http.StatusFound, true},
		{"not found", http.StatusNotFound, false},
		{"server error", http.StatusInternalServerError, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.status)
			}))
			defer srv.Close()
			if got := healthy(srv.URL, 0); got != tt.want {
				t.Errorf("healthy(%d) = %v, want %v", tt.status, got, tt.want)
			}
		})
	}
}

// statusOf returns the current state of one key, or "" when it is unknown.
func statusOf(m *Manager, key string) string {
	for _, st := range m.List() {
		if st.Key == key {
			return st.State
		}
	}
	return ""
}

// Without a health URL, readiness means the assigned port accepts TCP: a live
// process that never listens is still starting, not up.
func TestNoHealthURLMeansPortAccepts(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not on PATH")
	}
	m, _, _ := newManager(t)
	work := t.TempDir()

	dead := Spec{Key: "p//dead", Project: "p", Service: "dead", Cmd: "sleep 30", Dir: work}
	if _, err := m.Up(dead); err != nil {
		t.Fatalf("Up dead: %v", err)
	}
	t.Cleanup(func() { _ = m.Down(dead.Key) })

	live := Spec{
		Key:     "p//live",
		Project: "p",
		Service: "live",
		Cmd:     "exec python3 -m http.server $PORT --bind 127.0.0.1",
		Dir:     work,
	}
	if _, err := m.Up(live); err != nil {
		t.Fatalf("Up live: %v", err)
	}
	t.Cleanup(func() { _ = m.Down(live.Key) })

	if got := statusOf(m, dead.Key); got != "starting" {
		t.Errorf("process without a listener = %q, want starting", got)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if statusOf(m, live.Key) == "up" {
			if got := statusOf(m, dead.Key); got != "starting" {
				t.Errorf("process without a listener = %q, want starting", got)
			}
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("python http.server never became up")
}

func TestLogsArePrivate(t *testing.T) {
	dir := t.TempDir()
	logDir := filepath.Join(dir, "logs")
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		t.Fatalf("mkdir logs: %v", err)
	}
	key := "p//web"
	logPath := filepath.Join(logDir, safeName(key)+".log")
	if err := os.WriteFile(logPath, []byte("previous run\n"), 0o644); err != nil {
		t.Fatalf("seed log: %v", err)
	}
	if err := os.Chmod(logPath, 0o644); err != nil {
		t.Fatalf("chmod seed log: %v", err)
	}

	m := New(ports.New(dir), logDir, filepath.Join(dir, "procs.json"))
	t.Cleanup(m.Wait)
	spec := Spec{
		Key:     key,
		Project: "p",
		Service: "web",
		Cmd:     "sleep 30",
		Dir:     t.TempDir(),
	}
	t.Cleanup(func() { _ = m.Down(key) })

	if _, err := m.Up(spec); err != nil {
		t.Fatalf("Up: %v", err)
	}

	fi, err := os.Stat(logPath)
	if err != nil {
		t.Fatalf("stat log: %v", err)
	}
	if got := fi.Mode().Perm(); got != 0o600 {
		t.Fatalf("log mode = %04o, want 0600", got)
	}
	di, err := os.Stat(logDir)
	if err != nil {
		t.Fatalf("stat log dir: %v", err)
	}
	if got := di.Mode().Perm(); got != 0o700 {
		t.Fatalf("log dir mode = %04o, want 0700", got)
	}
}

func TestPortAcceptsIPv6Loopback(t *testing.T) {
	ln, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skipf("IPv6 loopback unavailable: %v", err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	if !portAccepts(port) {
		t.Fatalf("portAccepts(%d) = false for an IPv6 loopback listener, want true", port)
	}
}

func TestHealthyFallsBackToIPv6Loopback(t *testing.T) {
	ln, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skipf("IPv6 loopback unavailable: %v", err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	port := ln.Addr().(*net.TCPAddr).Port
	if !healthy("http://127.0.0.1:"+strconv.Itoa(port)+"/", 0) {
		t.Fatalf("healthy() = false for an IPv6 loopback health server addressed as 127.0.0.1, want true")
	}
}
