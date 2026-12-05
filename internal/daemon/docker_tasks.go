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
		return errorf(CodeStartFailed, "service %q: %w", s.ID, err)
	}
	if err := d.docker.Up(p.Dir, gen, composeProject(p.ID)); err != nil {
		return errorf(CodeStartFailed, "service %q: %w", s.ID, err)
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

// dockerProbeTTL is how long a compose running-state probe is reused. The
// dashboard polls every two seconds, so 5 s is one probe per few polls.
var dockerProbeTTL = 5 * time.Second

// invalidateDocker drops the cached probe so the next status reflects the
// change immediately instead of waiting for the TTL.
func (d *Daemon) invalidateDocker(project, service string) {
	d.mu.Lock()
	delete(d.dockerCache, composeCacheKey(project, service))
	d.mu.Unlock()
}

// composeCacheKey scopes a cached probe to one service. Two services of the
// same compose project (db, redis) have independent live states.
func composeCacheKey(project, service string) string {
	return composeProject(project) + "/" + service
}

type dockerProbe struct {
	up bool
	at time.Time
}

// addDockerUser records that an instance started the project's compose
// services, so another worktree's Down cannot stop a shared database.
func (d *Daemon) addDockerUser(project, worktree string) {
	k := key(project, worktree, "")
	cp := composeProject(project)
	d.mu.Lock()
	users := d.dockerUsers[cp]
	if users == nil {
		users = map[string]bool{}
		d.dockerUsers[cp] = users
	}
	users[k] = true
	d.mu.Unlock()
}

// removeDockerUser drops an instance from the compose user set.
func (d *Daemon) removeDockerUser(project, worktree string) {
	k := key(project, worktree, "")
	cp := composeProject(project)
	d.mu.Lock()
	if users := d.dockerUsers[cp]; users != nil {
		delete(users, k)
		if len(users) == 0 {
			delete(d.dockerUsers, cp)
		}
	}
	d.mu.Unlock()
}

// composeRunning probes a container, cached briefly: the dashboard polls every
// two seconds and a `docker compose ps` per service per poll is too much. The
// cache is per service: services of one compose project (db, redis) report
// independent live states.
func (d *Daemon) composeRunning(p config.Project, s config.Service) bool {
	cp := composeProject(p.ID)
	cacheKey := composeCacheKey(p.ID, s.ID)

	d.mu.Lock()
	if probe, ok := d.dockerCache[cacheKey]; ok && time.Since(probe.at) < dockerProbeTTL {
		d.mu.Unlock()
		return probe.up
	}
	d.mu.Unlock()

	gen := d.generatedCompose(p.ID, s.ID)
	up := false
	if _, err := os.Stat(gen); err == nil {
		if _, selected, err := d.ensureComposed(p, s); err == nil {
			if running, err := d.docker.Running(p.Dir, gen, cp, selected); err == nil {
				up = running
			}
		}
	}

	d.mu.Lock()
	d.dockerCache[cacheKey] = dockerProbe{up: up, at: time.Now()}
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

// keepDocker reports whether another instance of the same project still uses
// the shared compose services. It checks both the instances that started them
// through Up and the supervisor processes of another worktree. The returned
// owner is what the notice names.
func (d *Daemon) keepDocker(project, worktreeTag string) (bool, string) {
	self := key(project, worktreeTag, "")
	d.mu.Lock()
	for user := range d.dockerUsers[composeProject(project)] {
		if user != self {
			d.mu.Unlock()
			return true, user
		}
	}
	d.mu.Unlock()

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
