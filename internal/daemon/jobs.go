package daemon

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"localtrees/internal/config"
	"localtrees/internal/worktree"
)

// taskOutputLimit is how much of the task output is kept: only the tail, so a
// noisy task cannot exhaust the daemon's memory.
const taskOutputLimit = 64 << 10

// taskRetention is how long a finished job stays queryable before it is swept.
const taskRetention = 10 * time.Minute

// outputBuffer is a goroutine-safe writer that keeps the last taskOutputLimit
// bytes and records whether anything was dropped.
type outputBuffer struct {
	mu        sync.Mutex
	buf       []byte
	truncated bool
}

func (b *outputBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf = append(b.buf, p...)
	if drop := len(b.buf) - taskOutputLimit; drop > 0 {
		copy(b.buf, b.buf[drop:])
		b.buf = b.buf[:taskOutputLimit]
		b.truncated = true
	}
	return len(p), nil
}

func (b *outputBuffer) snapshot() (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf), b.truncated
}

// job is one running or finished task invocation.
type job struct {
	id     string
	key    string
	cancel context.CancelFunc
	output *outputBuffer
	done   chan struct{}

	mu         sync.Mutex
	result     TaskResult
	finishedAt time.Time
}

func (j *job) complete(res TaskResult) {
	j.mu.Lock()
	j.result = res
	j.finishedAt = time.Now()
	j.mu.Unlock()
}

func (j *job) isDone() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return !j.finishedAt.IsZero()
}

// snapshot returns the final result once done, otherwise a running view with
// the current output tail.
func (j *job) snapshot() (TaskResult, bool) {
	out, truncated := j.output.snapshot()
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.finishedAt.IsZero() {
		return TaskResult{State: "running", Output: out, Truncated: truncated, Job: j.id}, false
	}
	return j.result, true
}

func newJobID() (string, error) {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generating task job id: %w", err)
	}
	return hex.EncodeToString(raw[:]), nil
}

// resolveTask resolves a path and task id exactly like RunTask used to, brings
// the task's dependencies up and returns the command directory and job key.
func (d *Daemon) resolveTask(path, id string) (config.Task, string, string, error) {
	inst, err := d.Resolve(path)
	if err != nil {
		return config.Task{}, "", "", err
	}
	store, _, err := config.LoadDir(d.cfgDir)
	if err != nil {
		return config.Task{}, "", "", errorf(CodeConfigInvalid, "%v", err)
	}
	p, ok := store.Projects[inst.Project]
	if !ok {
		return config.Task{}, "", "", errorf(CodeConfigInvalid, "project %q disappeared from config", inst.Project)
	}

	tasks, err := p.TaskList()
	if err != nil {
		return config.Task{}, "", "", err
	}
	var task *config.Task
	for i := range tasks {
		if tasks[i].ID == id {
			task = &tasks[i]
			break
		}
	}
	if task == nil {
		return config.Task{}, "", "", errorf(CodeUnknownTask, "task %q does not exist in %s", id, inst.Project)
	}

	if len(task.Needs) > 0 {
		if _, err := d.Up(inst.Dir, task.Needs); err != nil {
			return config.Task{}, "", "", errorf(CodeStartFailed, "starting dependencies of %q: %v", id, err)
		}
	}

	dir := inst.Dir
	if task.Dir != "" {
		dir = filepath.Join(inst.Dir, task.Dir)
	}
	if !worktree.DirExists(dir) {
		return config.Task{}, "", "", errorf(CodeStartFailed, "task %q: directory %s does not exist", id, dir)
	}
	return *task, key(inst.Project, inst.Worktree, id), dir, nil
}

// sweepJobs drops finished jobs older than the retention window. There is no
// background goroutine: every job entry point sweeps lazily.
func (d *Daemon) sweepJobs() {
	now := time.Now()
	d.jobsMu.Lock()
	defer d.jobsMu.Unlock()
	for id, j := range d.jobs {
		j.mu.Lock()
		expired := !j.finishedAt.IsZero() && now.Sub(j.finishedAt) > taskRetention
		j.mu.Unlock()
		if expired {
			delete(d.jobs, id)
		}
	}
}

// StartTask brings the task's dependencies up and starts it in its own process
// group, returning a job id. A second call for a task that is still running
// returns that job's id instead of starting another process.
func (d *Daemon) StartTask(path, id string, limit time.Duration) (string, error) {
	task, jobKey, dir, err := d.resolveTask(path, id)
	if err != nil {
		return "", err
	}
	if limit <= 0 {
		limit = 10 * time.Minute
	}

	d.sweepJobs()

	d.jobsMu.Lock()
	for _, j := range d.jobs {
		if j.key == jobKey && !j.isDone() {
			jobID := j.id
			d.jobsMu.Unlock()
			return jobID, nil
		}
	}

	jobID, err := newJobID()
	if err != nil {
		d.jobsMu.Unlock()
		return "", err
	}

	ctx, cancel := context.WithTimeout(context.Background(), limit)
	shell, args := "bash", []string{"-lc", task.Cmd}
	if _, err := exec.LookPath("bash"); err != nil {
		shell, args = "sh", []string{"-c", task.Cmd}
	}

	cmd := exec.CommandContext(ctx, shell, args...)
	cmd.Dir = dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// Kill the whole process group, not just the shell: a task can leave
	// children behind and they must not outlive cancellation.
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	// A background child that inherits stdout must not hang Wait forever.
	cmd.WaitDelay = 2 * time.Second

	buf := &outputBuffer{}
	cmd.Stdout = buf
	cmd.Stderr = buf

	if err := cmd.Start(); err != nil {
		cancel()
		d.jobsMu.Unlock()
		return "", err
	}

	j := &job{
		id:     jobID,
		key:    jobKey,
		cancel: cancel,
		output: buf,
		done:   make(chan struct{}),
	}
	d.jobs[jobID] = j
	d.jobsMu.Unlock()

	go func() {
		_ = cmd.Wait()
		ctxErr := ctx.Err()
		cancel()

		out, truncated := buf.snapshot()
		res := TaskResult{Output: out, Truncated: truncated, Job: jobID}
		if cmd.ProcessState != nil {
			res.Exit = cmd.ProcessState.ExitCode()
		}
		switch {
		case errors.Is(ctxErr, context.DeadlineExceeded):
			res.State = "timeout"
		case errors.Is(ctxErr, context.Canceled):
			res.State = "canceled"
		default:
			res.State = "done"
		}
		j.complete(res)
		close(j.done)
	}()

	return jobID, nil
}

// WaitTask waits up to wait for the job to finish. If it does not finish in
// time it returns State "running" with the job id; it never blocks longer than
// wait (a non-positive wait returns immediately).
func (d *Daemon) WaitTask(jobID string, wait time.Duration) (TaskResult, error) {
	d.sweepJobs()

	d.jobsMu.Lock()
	j, ok := d.jobs[jobID]
	d.jobsMu.Unlock()
	if !ok {
		return TaskResult{}, errorf(CodeUnknownJob, "unknown task job %q", jobID)
	}

	if wait <= 0 {
		res, _ := j.snapshot()
		return res, nil
	}

	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-j.done:
		res, _ := j.snapshot()
		return res, nil
	case <-timer.C:
		res, _ := j.snapshot()
		return res, nil
	}
}

// CancelTask cancels a running job (killing its process group) and waits up to
// five seconds for the outcome.
func (d *Daemon) CancelTask(jobID string) (TaskResult, error) {
	d.jobsMu.Lock()
	j, ok := d.jobs[jobID]
	d.jobsMu.Unlock()
	if !ok {
		return TaskResult{}, errorf(CodeUnknownJob, "unknown task job %q", jobID)
	}
	j.cancel()
	return d.WaitTask(jobID, 5*time.Second)
}
