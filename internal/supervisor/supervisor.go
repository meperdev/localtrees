// Package supervisor runs one dev-server process per service and keeps it in
// its own process group, so stopping a worktree never touches a process
// localtrees did not start.
package supervisor

import (
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"localtrees/internal/ports"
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
	cmd    *exec.Cmd
	port   int
	log    string
	start  time.Time
	exited bool
}

// Manager owns every process localtrees started in this daemon.
type Manager struct {
	mu     sync.Mutex
	procs  map[string]*proc
	alloc  *ports.Allocator
	logDir string
}

// New builds a manager. logDir is where per-service logs are appended.
func New(alloc *ports.Allocator, logDir string) *Manager {
	_ = os.MkdirAll(logDir, 0o755)
	return &Manager{procs: map[string]*proc{}, alloc: alloc, logDir: logDir}
}

// Up starts a service unless the same key is already running. It is
// idempotent: calling it twice returns the live status, not a second process.
func (m *Manager) Up(s Spec) (Status, error) {
	m.mu.Lock()
	if p, ok := m.procs[s.Key]; ok && !p.exited {
		st := p.status(m)
		m.mu.Unlock()
		return st, nil
	}
	m.mu.Unlock()

	port, err := m.alloc.Acquire(s.Key, s.Port)
	if err != nil {
		return Status{}, err
	}

	logPath := filepath.Join(m.logDir, safeName(s.Key)+".log")
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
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
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	fmt.Fprintf(f, "\n=== localtrees %s %s (port %d) ===\n", time.Now().Format(time.RFC3339), s.Key, port)

	if err := c.Start(); err != nil {
		f.Close()
		m.alloc.Release(s.Key)
		return Status{}, fmt.Errorf("arrancar %s: %w", s.Key, err)
	}
	f.Close() // the child holds its own copy

	p := &proc{spec: s, cmd: c, port: port, log: logPath, start: time.Now()}

	m.mu.Lock()
	m.procs[s.Key] = p
	m.mu.Unlock()

	go func() {
		_ = c.Wait()
		m.mu.Lock()
		p.exited = true
		m.mu.Unlock()
		m.alloc.Release(s.Key)
	}()

	return p.status(m), nil
}

// Down stops the process group of key. It never signals a process it did not
// start: the group was created by this daemon.
func (m *Manager) Down(key string) error {
	m.mu.Lock()
	p, ok := m.procs[key]
	m.mu.Unlock()
	if !ok || p.cmd.Process == nil {
		return nil
	}

	pid := p.cmd.Process.Pid
	_ = syscall.Kill(-pid, syscall.SIGTERM)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		m.mu.Lock()
		done := p.exited
		m.mu.Unlock()
		if done {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}

	_ = syscall.Kill(-pid, syscall.SIGKILL)
	m.alloc.Release(key)
	return nil
}

// DownAll stops every process of a project/worktree pair.
func (m *Manager) DownAll(prefix string) error {
	for _, st := range m.List() {
		if strings.HasPrefix(st.Key, prefix) {
			if err := m.Down(st.Key); err != nil {
				return err
			}
		}
	}
	return nil
}

// List returns every process this daemon knows about, in stable order.
func (m *Manager) List() []Status {
	m.mu.Lock()
	defer m.mu.Unlock()

	out := make([]Status, 0, len(m.procs))
	for _, p := range m.procs {
		out = append(out, p.status(m))
	}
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

func (p *proc) status(m *Manager) Status {
	st := Status{
		Key:      p.spec.Key,
		Project:  p.spec.Project,
		Worktree: p.spec.Worktree,
		Service:  p.spec.Service,
		Port:     p.port,
		LogPath:  p.log,
		Started:  p.start.Format(time.RFC3339),
	}
	if p.cmd.Process != nil {
		st.PID = p.cmd.Process.Pid
	}
	switch {
	case p.exited:
		st.State = "exited"
	case healthy(p.spec.HealthURL, p.port):
		st.State = "up"
	default:
		st.State = "starting"
	}
	return st
}

// healthy probes an optional health URL. No URL means "the process is alive",
// which is the best signal available without assuming an HTTP service.
func healthy(tpl string, port int) bool {
	if tpl == "" {
		return true
	}
	u := strings.ReplaceAll(tpl, "{port}", strconv.Itoa(port))
	client := http.Client{Timeout: 700 * time.Millisecond}
	res, err := client.Get(u)
	if err != nil {
		return false
	}
	res.Body.Close()
	return res.StatusCode < 500
}

func safeName(key string) string {
	return strings.NewReplacer("/", "_", "\\", "_", " ", "_").Replace(key)
}
