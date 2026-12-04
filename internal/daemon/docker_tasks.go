package daemon

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"localtrees/internal/config"
	"localtrees/internal/docker"
)

// TaskView is one declared task as a client sees it.
type TaskView struct {
	ID    string   `json:"id"`
	Label string   `json:"label"`
	Cmd   string   `json:"cmd"`
	Needs []string `json:"needs,omitempty"`
}

// composeProject is the isolated docker project name for a localtrees project.
func composeProject(id string) string { return docker.ComposeProjectName(id) }

// composeSource resolves the compose path against the project root, not the
// worktree: the database is shared by every worktree of a project.
func composeSource(p config.Project, s config.Service) string {
	if filepath.IsAbs(s.Compose) {
		return s.Compose
	}
	return filepath.Join(p.Dir, s.Compose)
}

func (d *Daemon) generatedCompose(project, service string) string {
	return filepath.Join(d.runtimeDir, project+"."+service+".compose.json")
}

// ensureComposed writes the isolated compose file and returns its path plus
// the compose service key it maps to.
func (d *Daemon) ensureComposed(p config.Project, s config.Service) (string, string, error) {
	raw, err := d.docker.Config(p.Dir, composeSource(p, s))
	if err != nil {
		return "", "", err
	}
	isolated, selected, err := docker.Isolate(raw, composeProject(p.ID), s.Container, s.Port)
	if err != nil {
		return "", "", err
	}
	body, err := json.MarshalIndent(isolated, "", "  ")
	if err != nil {
		return "", "", err
	}
	gen := d.generatedCompose(p.ID, s.ID)
	if err := os.WriteFile(gen, body, 0o600); err != nil {
		return "", "", err
	}
	return gen, selected, nil
}

func (d *Daemon) composeUp(p config.Project, s config.Service) error {
	gen, _, err := d.ensureComposed(p, s)
	if err != nil {
		return errorf(CodeStartFailed, "service %q: %v", s.ID, err)
	}
	if err := d.docker.Up(p.Dir, gen, composeProject(p.ID)); err != nil {
		return errorf(CodeStartFailed, "service %q: %v", s.ID, err)
	}
	d.invalidateDocker(p.ID, s.ID)
	return nil
}

func (d *Daemon) composeDown(p config.Project, s config.Service) error {
	gen := d.generatedCompose(p.ID, s.ID)
	if _, err := os.Stat(gen); err != nil {
		var err2 error
		gen, _, err2 = d.ensureComposed(p, s)
		if err2 != nil {
			return fmt.Errorf("service %q: %w", s.ID, err2)
		}
	}
	if err := d.docker.Down(p.Dir, gen, composeProject(p.ID)); err != nil {
		return fmt.Errorf("service %q: %w", s.ID, err)
	}
	d.invalidateDocker(p.ID, s.ID)
	return nil
}

// invalidateDocker drops the cached probe so the next status reflects the
// change immediately instead of waiting for the TTL.
func (d *Daemon) invalidateDocker(project, service string) {
	d.mu.Lock()
	delete(d.dockerCache, project+"/"+service)
	d.mu.Unlock()
}

type dockerProbe struct {
	up bool
	at time.Time
}

// composeRunning probes a container, cached briefly: the dashboard polls every
// two seconds and a `docker compose ps` per service per poll is too much.
func (d *Daemon) composeRunning(p config.Project, s config.Service) bool {
	key := p.ID + "/" + s.ID

	d.mu.Lock()
	if probe, ok := d.dockerCache[key]; ok && time.Since(probe.at) < 3*time.Second {
		d.mu.Unlock()
		return probe.up
	}
	d.mu.Unlock()

	gen := d.generatedCompose(p.ID, s.ID)
	up := false
	if _, err := os.Stat(gen); err == nil {
		if _, selected, err := d.ensureComposed(p, s); err == nil {
			if running, err := d.docker.Running(p.Dir, gen, composeProject(p.ID), selected); err == nil {
				up = running
			}
		}
	}

	d.mu.Lock()
	d.dockerCache[key] = dockerProbe{up: up, at: time.Now()}
	d.mu.Unlock()
	return up
}

// TaskResult is the outcome of a declared task. State is "running" while the
// job is still going and "done", "timeout" or "canceled" once it finishes.
// Non-zero exits are not errors: Exit keeps the command's code.
type TaskResult struct {
	Exit      int    `json:"exit"`
	Output    string `json:"output"`
	State     string `json:"state"`
	Job       string `json:"job,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
}

// RunTask brings the task's dependencies up and blocks until it finishes. It
// keeps the previous behaviour for existing callers: a task that hits its
// limit returns the result plus a timeout error.
func (d *Daemon) RunTask(path, id string, timeout time.Duration) (TaskResult, error) {
	limit := timeout
	if limit <= 0 {
		limit = 10 * time.Minute
	}
	job, err := d.StartTask(path, id, limit)
	if err != nil {
		return TaskResult{}, err
	}
	for {
		res, err := d.WaitTask(job, time.Minute)
		if err != nil {
			return TaskResult{}, err
		}
		if res.State == "running" {
			continue
		}
		if res.State == "timeout" {
			return res, fmt.Errorf("task %q exceeded its time limit of %s", id, limit)
		}
		return res, nil
	}
}

// dockerReady is the user-facing reason docker services cannot start.
func (d *Daemon) dockerReady() error { return d.docker.Available() }

// keepDocker reports whether another worktree of the same project still has a
// live managed service, in which case the shared database must stay up.
func (d *Daemon) keepDocker(project, worktreeTag string) (bool, string) {
	for _, st := range d.mgr.List() {
		if st.Project != project || st.Worktree == worktreeTag || st.State == "exited" {
			continue
		}
		return true, st.Key
	}
	return false, ""
}

// tasksFor is the client view of the declared tasks.
func tasksFor(p config.Project) []TaskView {
	list, err := p.TaskList()
	if err != nil || len(list) == 0 {
		return nil
	}
	out := make([]TaskView, 0, len(list))
	for _, t := range list {
		out = append(out, TaskView{ID: t.ID, Label: t.Label, Cmd: t.Cmd, Needs: t.Needs})
	}
	return out
}
