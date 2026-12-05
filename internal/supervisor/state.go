package supervisor

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"

	procgroup "localtrees/internal/proc"
)

// record is one live process as persisted in procs.json. PID is also the
// process group id. Start is the kernel start-time token that proves the pid
// still belongs to the process we started, not a recycled one.
type record struct {
	Key      string `json:"key"`
	Project  string `json:"project"`
	Worktree string `json:"worktree"`
	Service  string `json:"service"`
	Health   string `json:"health"`
	PID      int    `json:"pid"`
	Start    string `json:"start"`
	Port     int    `json:"port"`
	Log      string `json:"log"`
}

// readState loads procs.json into a map keyed by proc key. A missing or corrupt
// file is empty state: losing adoption costs a restart, not correctness.
func readState(path string) map[string]record {
	out := map[string]record{}
	if path == "" {
		return out
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	if err := json.Unmarshal(raw, &out); err != nil || out == nil {
		return map[string]record{}
	}
	return out
}

// writeState atomically replaces path with recs: a temp file in the same
// directory, fsync, then rename. A reader never sees a half-written file.
func writeState(path string, recs map[string]record) error {
	if path == "" {
		return nil
	}
	raw, err := json.MarshalIndent(recs, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".procs-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name) // a successful rename makes this a no-op

	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, path); err != nil {
		return err
	}
	// Make the rename durable too. Directory fsync is unsupported on some
	// platforms (EINVAL); that is not a write failure.
	if fd, err := os.Open(dir); err == nil {
		if err := fd.Sync(); err != nil && !errors.Is(err, syscall.EINVAL) {
			fd.Close()
			return err
		}
		_ = fd.Close()
	}
	return nil
}

// adopt loads procs.json and adopts every record whose process group is still
// alive and whose start-time token still matches. Everything else is dropped
// without signalling it: a recycled pid must never be mistaken for our child.
func (m *Manager) adopt() {
	type adoption struct {
		key string
		p   *proc
	}
	recs := readState(m.statePath)
	var adopted []adoption
	for key, r := range recs {
		if r.PID <= 0 || !procgroup.GroupAlive(r.PID) {
			continue
		}
		token, ok := procStartTime(r.PID)
		if !ok || token != r.Start {
			continue
		}
		adopted = append(adopted, adoption{key: key, p: &proc{
			spec: Spec{
				Key:       key,
				Project:   r.Project,
				Worktree:  r.Worktree,
				Service:   r.Service,
				HealthURL: r.Health,
			},
			pid:   r.PID,
			port:  r.Port,
			log:   r.Log,
			start: time.Now(),
			token: r.Start,
		}})
	}

	// Insert every adopted proc under one lock, then start the watchers only
	// after the map is complete, so a watcher never observes a partial map.
	m.mu.Lock()
	for _, a := range adopted {
		m.procs[a.key] = a.p
	}
	m.mu.Unlock()

	// alloc.Adopt stays outside m.mu: the lock order is m.mu, then alloc.mu.
	for _, a := range adopted {
		m.alloc.Adopt(a.key, a.p.port)
	}
	for _, a := range adopted {
		key, p := a.key, a.p
		m.bg.Add(1)
		go func() {
			defer m.bg.Done()
			m.watchAdopted(key, p)
		}()
	}

	// Drop the records that were not adopted so the next start starts clean.
	m.persist()
}

// watchAdopted polls an adopted process group because there is no *exec.Cmd to
// Wait on. When the group disappears it records the exit under the same lease
// rule as the Up goroutine.
func (m *Manager) watchAdopted(key string, p *proc) {
	for {
		time.Sleep(500 * time.Millisecond)
		dead := !procgroup.GroupAlive(p.pid)
		// A readable token that no longer matches means the pid was recycled
		// into another process group; the group we adopted is gone.
		if !dead && p.token != "" {
			if token, ok := procStartTime(p.pid); ok && token != p.token {
				dead = true
			}
		}
		if dead {
			m.markExited(p, key)
			return
		}
		m.mu.Lock()
		done := p.exited || m.procs[key] != p
		m.mu.Unlock()
		if done {
			return
		}
	}
}

// persist writes every non-exited proc. It snapshots under the manager lock and
// writes outside it; errors go to stderr and never abort a command.
func (m *Manager) persist() {
	m.persistMu.Lock()
	defer m.persistMu.Unlock()

	m.mu.Lock()
	recs := make(map[string]record, len(m.procs))
	for key, p := range m.procs {
		if p.exited {
			continue
		}
		recs[key] = p.record()
	}
	m.mu.Unlock()

	if err := writeState(m.statePath, recs); err != nil {
		fmt.Fprintf(os.Stderr, "localtrees: state %s: %v\n", m.statePath, err)
		m.stateErr = err
		return
	}
	m.stateErr = nil
}

// StateError reports the last procs.json write failure, or nil when the last
// write succeeded. Persist errors never abort a command; this lets a later unit
// surface them without parsing stderr.
func (m *Manager) StateError() error {
	m.persistMu.Lock()
	defer m.persistMu.Unlock()
	return m.stateErr
}

func (p *proc) record() record {
	return record{
		Key:      p.spec.Key,
		Project:  p.spec.Project,
		Worktree: p.spec.Worktree,
		Service:  p.spec.Service,
		Health:   p.spec.HealthURL,
		PID:      p.pid,
		Start:    p.token,
		Port:     p.port,
		Log:      p.log,
	}
}
