// Package supervisor runs one dev-server process per service and keeps it in
// its own process group, so stopping a worktree never touches a process
// localtrees did not start.
package supervisor

import (
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"localtrees/internal/ports"
	procgroup "localtrees/internal/proc"
)

// Spec is one process to run.
type Spec struct {
	Key       string // "<project>/<worktree>/<service>", stable identity
	Project   string
	Worktree  string
	Service   string
	Cmd       string // may contain {port}
	Dir       string // working directory, absolute
	HealthURL string // may contain {port}
	Port      int    // declared port; preferred when free, not required
}

// Status is the observable state of one managed process.
type Status struct {
	Key      string `json:"key"`
	Project  string `json:"project"`
	Worktree string `json:"worktree"`
	Service  string `json:"service"`
	Port     int    `json:"port"`
	PID      int    `json:"pid"`
	State    string `json:"state"` // starting|up|exited
	LogPath  string `json:"log"`
	Started  string `json:"started,omitempty"`
}

type proc struct {
	spec   Spec
	pid    int // also the process group id (Setpgid)
	port   int
	log    string
	start  time.Time
	token  string // /proc start-time token, "" when unavailable
	exited bool
}

// Manager owns every process localtrees started in this daemon, including the
// ones adopted from a previous daemon.
type Manager struct {
	mu        sync.Mutex
	procs     map[string]*proc
	keyMu     map[string]*sync.Mutex // one mutex per key, guarded by mu
	persistMu sync.Mutex             // serializes procs.json writes
	bg        sync.WaitGroup         // Wait and adopted-watcher goroutines
	stateErr  error                  // last persist failure, guarded by persistMu
	alloc     *ports.Allocator
	logDir    string
	statePath string
}

// New builds a manager. logDir is where per-service logs are appended and
// statePath is the procs.json this manager adopts and persists.
func New(alloc *ports.Allocator, logDir, statePath string) *Manager {
	_ = os.MkdirAll(logDir, 0o700)
	// MkdirAll honours the umask and leaves an old directory untouched.
	_ = os.Chmod(logDir, 0o700)
	m := &Manager{
		procs:     map[string]*proc{},
		keyMu:     map[string]*sync.Mutex{},
		alloc:     alloc,
		logDir:    logDir,
		statePath: statePath,
	}
	m.adopt()
	return m
}

// lockKey serializes Up and Down for one key and returns the unlock func. The
// key mutex is created under mu and held for the whole operation, so two
// concurrent Up calls cannot both pass the "already running?" check.
func (m *Manager) lockKey(key string) func() {
	m.mu.Lock()
	mu, ok := m.keyMu[key]
	if !ok {
		mu = &sync.Mutex{}
		m.keyMu[key] = mu
	}
	m.mu.Unlock()
	mu.Lock()
	return mu.Unlock
}

// Up starts a service unless the same key is already running. It is
// idempotent: calling it twice returns the live status, not a second process.
func (m *Manager) Up(s Spec) (Status, error) {
	unlock := m.lockKey(s.Key)
	defer unlock()

	m.mu.Lock()
	if p, ok := m.procs[s.Key]; ok && !p.exited {
		sn := p.snap()
		m.mu.Unlock()
		return sn.status(), nil
	}
	m.mu.Unlock()

	port, err := m.alloc.Acquire(s.Key, s.Port)
	if err != nil {
		return Status{}, err
	}

	logPath := filepath.Join(m.logDir, safeName(s.Key)+".log")
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		m.alloc.Release(s.Key)
		return Status{}, fmt.Errorf("log %s: %w", logPath, err)
	}
	// A log created by an older version is 0644; tighten it on the next Up.
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		m.alloc.Release(s.Key)
		return Status{}, fmt.Errorf("log %s: %w", logPath, err)
	}

	cmdline := strings.ReplaceAll(s.Cmd, "{port}", strconv.Itoa(port))
	c := exec.Command("/bin/sh", "-lc", cmdline)
	c.Dir = s.Dir
	c.Env = append(os.Environ(), "PORT="+strconv.Itoa(port))
	c.Stdout = f
	c.Stderr = f
	c.Stdin = nil
	c.SysProcAttr = procgroup.NewGroupAttr()

	fmt.Fprintf(f, "\n=== localtrees %s %s (port %d) ===\n", time.Now().Format(time.RFC3339), s.Key, port)

	if err := c.Start(); err != nil {
		f.Close()
		m.alloc.Release(s.Key)
		return Status{}, fmt.Errorf("starting %s: %w", s.Key, err)
	}
	f.Close() // the child holds its own copy

	p := &proc{spec: s, pid: c.Process.Pid, port: port, log: logPath, start: time.Now()}
	if token, ok := procStartTime(p.pid); ok {
		p.token = token
	}

	m.mu.Lock()
	m.procs[s.Key] = p
	sn := p.snap()
	m.mu.Unlock()
	m.persist()

	m.bg.Add(1)
	go func() {
		defer m.bg.Done()
		_ = c.Wait()
		m.markExited(p, s.Key)
	}()

	return sn.status(), nil
}

// Wait blocks until every Wait and adopted-watcher goroutine has finished.
// Tests and orderly embeddings call it before removing their runtime dir so no
// late persist can write into a directory that is already gone. serve never
// calls it: it would block until every child exits, and shutdown must leave
// children running for the next daemon to adopt.
func (m *Manager) Wait() { m.bg.Wait() }

// Down stops the process group of key. It never signals a process it did not
// start: the group was created by this daemon. It waits for the whole group,
// not just the leader, so grandchildren that outlive the shell leader die too.
func (m *Manager) Down(key string) error {
	unlock := m.lockKey(key)
	defer unlock()

	m.mu.Lock()
	p, ok := m.procs[key]
	pid := 0
	if ok {
		pid = p.pid
	}
	m.mu.Unlock()
	if !ok || pid == 0 {
		return nil
	}

	// Never signal a pid that was recycled into an unrelated live process. When
	// the leader itself is gone the token cannot be read, but the group may
	// still hold survivors that Down must kill, so only a readable mismatch
	// aborts. groupAlive below covers the recycled-into-another-group case.
	if p.token != "" {
		if token, tokOK := procStartTime(pid); tokOK && token != p.token {
			m.markExitedLocked(p, key)
			return nil
		}
	}

	pgid := pid // Setpgid makes the leader the group leader: pid == pgid.
	if !procgroup.GroupAlive(pgid) {
		// Nothing to signal. This also covers an already-exited process
		// whose pid may have been recycled into an unrelated group.
		m.markExitedLocked(p, key)
		return nil
	}

	_ = procgroup.SignalGroup(pgid, procgroup.Term)
	waitGroupDead(pgid, 5*time.Second)
	if procgroup.GroupAlive(pgid) {
		_ = procgroup.SignalGroup(pgid, procgroup.Kill)
		waitGroupDead(pgid, time.Second)
	}
	m.markExitedLocked(p, key)
	return nil
}

// markExitedLocked records the dead state and frees the live lease. The caller
// must hold the key lock: the current-proc check and the Release then cannot be
// interleaved by a concurrent Up that installs a newer proc for the same key.
// Down calls it while already holding the lock; the Wait goroutine and the
// adopted watcher call markExited, which takes the lock first.
func (m *Manager) markExitedLocked(p *proc, key string) {
	m.mu.Lock()
	p.exited = true
	current := m.procs[key] == p
	m.mu.Unlock()
	// Only free the lease if this proc is still current for the key: a Down
	// followed by an Up can install a newer proc whose lease must stay taken.
	if current {
		m.alloc.Release(key)
	}
	m.persist()
}

// markExited serializes the exit observation with Up by taking the key lock
// before markExitedLocked. It is idempotent: Down, the Wait goroutine and the
// adopted watcher may all report the same exit.
func (m *Manager) markExited(p *proc, key string) {
	unlock := m.lockKey(key)
	defer unlock()
	m.markExitedLocked(p, key)
}

func waitGroupDead(pgid int, d time.Duration) {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if !procgroup.GroupAlive(pgid) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// DownAll stops every process of a project/worktree pair. Keys are stopped in
// parallel so one SIGTERM-ignoring child does not delay the rest.
func (m *Manager) DownAll(prefix string) error {
	return m.downMatching(func(k string) bool { return strings.HasPrefix(k, prefix) })
}

// DownEverything stops every process this manager owns, in parallel. It is what
// `localtrees down --all` calls: the one explicit way to kill adopted children.
func (m *Manager) DownEverything() error {
	return m.downMatching(func(string) bool { return true })
}

// downMatching collects the matching keys and stops each under its own key
// lock, concurrently. It returns the first error in key order.
func (m *Manager) downMatching(match func(string) bool) error {
	m.mu.Lock()
	keys := make([]string, 0, len(m.procs))
	for k := range m.procs {
		if match(k) {
			keys = append(keys, k)
		}
	}
	m.mu.Unlock()
	sort.Strings(keys)

	errs := make([]error, len(keys))
	var wg sync.WaitGroup
	for i, k := range keys {
		i, k := i, k
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = m.Down(k)
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// List returns every process this daemon knows about, in stable order. The
// health probes run outside the lock and in parallel: with N hanging services
// this is one timeout, not N, and Up/Down are never blocked by a probe.
func (m *Manager) List() []Status {
	m.mu.Lock()
	snaps := make([]snap, 0, len(m.procs))
	for _, p := range m.procs {
		snaps = append(snaps, p.snap())
	}
	m.mu.Unlock()

	out := make([]Status, len(snaps))
	var wg sync.WaitGroup
	wg.Add(len(snaps))
	for i := range snaps {
		i := i
		go func() {
			defer wg.Done()
			out[i] = snaps[i].status()
		}()
	}
	wg.Wait()

	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// Statuses returns the status of the given keys, probing only those. Unknown
// keys are omitted. Like List, the health probes run outside the lock and in
// parallel, so one slow backend delays one poll and never blocks Up or Down.
func (m *Manager) Statuses(keys []string) []Status {
	m.mu.Lock()
	snaps := make([]snap, 0, len(keys))
	for _, k := range keys {
		if p, ok := m.procs[k]; ok {
			snaps = append(snaps, p.snap())
		}
	}
	m.mu.Unlock()

	out := make([]Status, len(snaps))
	var wg sync.WaitGroup
	wg.Add(len(snaps))
	for i := range snaps {
		i := i
		go func() {
			defer wg.Done()
			out[i] = snaps[i].status()
		}()
	}
	wg.Wait()
	return out
}

// LogPath returns the log file of a running key.
func (m *Manager) LogPath(key string) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.procs[key]
	if !ok {
		return "", false
	}
	return p.log, true
}

// snap is an immutable copy of a proc taken under the manager lock. Health is
// probed from the snapshot after the lock is released, never while holding it.
type snap struct {
	spec   Spec
	port   int
	pid    int
	log    string
	start  time.Time
	exited bool
}

func (p *proc) snap() snap {
	return snap{spec: p.spec, port: p.port, pid: p.pid, log: p.log, start: p.start, exited: p.exited}
}

func (s snap) status() Status {
	st := Status{
		Key:      s.spec.Key,
		Project:  s.spec.Project,
		Worktree: s.spec.Worktree,
		Service:  s.spec.Service,
		Port:     s.port,
		PID:      s.pid,
		LogPath:  s.log,
		Started:  s.start.Format(time.RFC3339),
	}
	switch {
	case s.exited:
		st.State = "exited"
	case healthy(s.spec.HealthURL, s.port):
		st.State = "up"
	default:
		st.State = "starting"
	}
	return st
}

// healthy reports whether a service is ready. With a health URL, only a 2xx or
// 3xx answer counts: a 4xx/5xx means the server answers but the app is not
// ready (or is broken). Without a health URL, readiness means the assigned
// loopback port accepts TCP; a process that is merely alive is not up yet.
func healthy(tpl string, port int) bool {
	if tpl == "" {
		return portAccepts(port)
	}
	u := strings.ReplaceAll(tpl, "{port}", strconv.Itoa(port))
	urls := []string{u}
	if parsed, err := url.Parse(u); err == nil {
		if host := parsed.Hostname(); host == "127.0.0.1" || host == "::1" {
			other := "::1"
			if host == "::1" {
				other = "127.0.0.1"
			}
			alt := *parsed
			alt.Host = net.JoinHostPort(other, parsed.Port())
			urls = append(urls, alt.String())
		}
	}
	client := http.Client{Timeout: 700 * time.Millisecond}
	for _, candidate := range urls {
		res, err := client.Get(candidate)
		if err != nil {
			continue
		}
		res.Body.Close()
		return res.StatusCode >= 200 && res.StatusCode < 400
	}
	return false
}

// portAccepts dials either loopback address the daemon may target: a service
// bound only to IPv6 localhost (modern Node) counts as listening too. A
// refused or timed-out connect means the service is still starting.
func portAccepts(port int) bool {
	if port <= 0 {
		return false
	}
	for _, host := range []string{"127.0.0.1", "::1"} {
		conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), 300*time.Millisecond)
		if err == nil {
			conn.Close()
			return true
		}
	}
	return false
}

func safeName(key string) string {
	return strings.NewReplacer("/", "_", "\\", "_", " ", "_").Replace(key)
}
