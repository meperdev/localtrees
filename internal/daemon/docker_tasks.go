package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"localtrees/internal/config"
	"localtrees/internal/docker"
	"localtrees/internal/worktree"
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
		return fmt.Errorf("servicio %q: %w", s.ID, err)
	}
	if err := d.docker.Up(p.Dir, gen, composeProject(p.ID)); err != nil {
		return fmt.Errorf("servicio %q: %w", s.ID, err)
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
			return fmt.Errorf("servicio %q: %w", s.ID, err2)
		}
	}
	if err := d.docker.Down(p.Dir, gen, composeProject(p.ID)); err != nil {
		return fmt.Errorf("servicio %q: %w", s.ID, err)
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

// TaskResult is the outcome of a declared task.
type TaskResult struct {
	Exit   int    `json:"exit"`
	Output string `json:"output"`
}

// RunTask brings the task's dependencies up and runs it in the worktree, with
// bash -lc so the command keeps the semantics the bash CLI gave it.
func (d *Daemon) RunTask(path, id string, timeout time.Duration) (TaskResult, error) {
	inst, err := d.Resolve(path)
	if err != nil {
		return TaskResult{}, err
	}
	store, _, err := config.LoadDir(d.cfgDir)
	if err != nil {
		return TaskResult{}, err
	}
	p, ok := store.Projects[inst.Project]
	if !ok {
		return TaskResult{}, fmt.Errorf("proyecto %q desapareció de la config", inst.Project)
	}

	tasks, err := p.TaskList()
	if err != nil {
		return TaskResult{}, err
	}
	var task *config.Task
	for i := range tasks {
		if tasks[i].ID == id {
			task = &tasks[i]
			break
		}
	}
	if task == nil {
		return TaskResult{}, fmt.Errorf("no existe la tarea %q en %s", id, inst.Project)
	}

	if len(task.Needs) > 0 {
		if _, err := d.Up(inst.Dir, task.Needs); err != nil {
			return TaskResult{}, fmt.Errorf("levantando dependencias de %q: %w", id, err)
		}
	}

	dir := inst.Dir
	if task.Dir != "" {
		dir = filepath.Join(inst.Dir, task.Dir)
	}
	if !worktree.DirExists(dir) {
		return TaskResult{}, fmt.Errorf("tarea %q: no existe el directorio %s", id, dir)
	}

	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	shell, args := "bash", []string{"-lc", task.Cmd}
	if _, err := exec.LookPath("bash"); err != nil {
		shell, args = "sh", []string{"-c", task.Cmd}
	}

	cmd := exec.CommandContext(ctx, shell, args...)
	cmd.Dir = dir
	out, runErr := cmd.CombinedOutput()

	res := TaskResult{Output: string(out)}
	if runErr != nil {
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) {
			res.Exit = exitErr.ExitCode()
		} else {
			return res, runErr
		}
	}
	if ctx.Err() == context.DeadlineExceeded {
		return res, fmt.Errorf("la tarea %q superó el tiempo límite de %s", id, timeout)
	}
	return res, nil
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
