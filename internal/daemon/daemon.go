// Package daemon ties the config, the git worktrees, the supervisor and the
// router together. It is the single source of truth: the CLI and the MCP
// server are clients of this, never parallel implementations.
package daemon

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"localtrees/internal/config"
	"localtrees/internal/docker"
	"localtrees/internal/ports"
	"localtrees/internal/router"
	"localtrees/internal/supervisor"
	"localtrees/internal/ui"
	"localtrees/internal/worktree"
)

// ServiceView is one service as a client sees it.
type ServiceView struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Managed bool   `json:"managed"`
	Port    int    `json:"port,omitempty"`
	Target  string `json:"target,omitempty"`
	URL     string `json:"url,omitempty"`
	State   string `json:"state"` // up|starting|exited|down|external|declared
	Open    bool   `json:"open,omitempty"`
}

// Instance is one project checked out at one worktree.
type Instance struct {
	Project  string        `json:"project"`
	Name     string        `json:"name"`
	Worktree string        `json:"worktree,omitempty"`
	Branch   string        `json:"branch,omitempty"`
	Dir      string        `json:"dir"`
	Repo     string        `json:"repo"`
	URL      string        `json:"url,omitempty"` // the service to open
	Services []ServiceView `json:"services"`
	Tasks    []TaskView    `json:"tasks,omitempty"`
	// RetryAfterMS is set when a requested service is still starting after an
	// Up wait: the client should retry its status read after that many ms.
	RetryAfterMS int `json:"retry_after_ms,omitempty"`
}

// Daemon holds the runtime state.
type Daemon struct {
	cfgDir      string
	proxyPort   int
	bind        string    // serve --bind; reported by /api/health
	startedAt   time.Time // daemon start; reported by /api/health
	runtimeDir  string
	mgr         *supervisor.Manager
	docker      *docker.Client
	mu          sync.Mutex
	dockerCache map[string]dockerProbe
	// dockerUsers records, per compose project, the instance keys that started
	// its compose services through Up. Down only stops compose when this set
	// is empty for every other instance.
	dockerUsers map[string]map[string]bool
	table       atomic.Pointer[router.Table]
	problems    atomic.Pointer[[]string]

	// instMuMu guards instMu. Use a separate mutex: d.mu guards dockerCache
	// and must not couple docker probes to Up/Down serialization.
	instMuMu  sync.Mutex
	instMu    map[string]*sync.Mutex // one mutex per project+worktree
	rebuildMu sync.Mutex             // serializes rebuild; no generation counter

	// jobsMu guards jobs, the registry of running and recently finished tasks.
	jobsMu sync.Mutex
	jobs   map[string]*job
}

// New builds a daemon. runtimeDir holds logs, port leases and generated
// compose files.
func New(cfgDir string, proxyPort int, runtimeDir string) *Daemon {
	d := &Daemon{
		cfgDir:      cfgDir,
		proxyPort:   proxyPort,
		startedAt:   time.Now(),
		runtimeDir:  runtimeDir,
		mgr:         supervisor.New(ports.New(runtimeDir), filepath.Join(runtimeDir, "logs"), filepath.Join(runtimeDir, "procs.json")),
		docker:      docker.Detect(),
		dockerCache: map[string]dockerProbe{},
		dockerUsers: map[string]map[string]bool{},
		instMu:      map[string]*sync.Mutex{},
		jobs:        map[string]*job{},
	}
	d.table.Store(emptyTable())
	d.problems.Store(&[]string{})
	return d
}

// Close waits until every supervisor background goroutine has finished, so no
// late persist writes into a runtime dir that is about to be removed. It never
// stops services: daemon shutdown must leave children running for the next
// daemon to adopt. serve does not call it (it would block until every child
// exits); it exists for tests and orderly embedding after Down/DownAll.
func (d *Daemon) Close() { d.mgr.Wait() }

// SetBind records the address the proxy listens on. The serve command calls it
// once at startup; /api/health reports it so a client can restart the daemon
// with the same bind.
func (d *Daemon) SetBind(bind string) {
	d.mu.Lock()
	d.bind = bind
	d.mu.Unlock()
}

// lockInstance serializes Up and Down for one project+worktree and returns the
// unlock func. The mutex is created under instMuMu and held for the whole
// operation, so concurrent Up and Down calls cannot interleave.
func (d *Daemon) lockInstance(project, worktree string) func() {
	k := key(project, worktree, "")
	d.instMuMu.Lock()
	mu, ok := d.instMu[k]
	if !ok {
		mu = &sync.Mutex{}
		d.instMu[k] = mu
	}
	d.instMuMu.Unlock()
	mu.Lock()
	return mu.Unlock
}

func emptyTable() *router.Table {
	t, err := router.NewTable(nil)
	if err != nil {
		panic(err) // impossible: no routes cannot be invalid
	}
	return t
}

// DashboardHost is the hostname that serves the control panel instead of a
// proxied backend.
const DashboardHost = "localtrees.localhost"

// Handler is the proxy. Unknown hosts get the router's 404.
//
// The table is swapped on every rebuild, so the handler must resolve it per
// request: capturing a snapshot here would freeze the routes at boot.
func (d *Daemon) Handler() http.Handler {
	proxy := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.table.Load().Handler().ServeHTTP(w, r)
	})
	dash := ui.Handler(d.API(), DashboardHost)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if router.NormalizeHost(r.Host) == DashboardHost {
			dash.ServeHTTP(w, r)
			return
		}
		proxy.ServeHTTP(w, r)
	})
}

// Routes returns the live table.
func (d *Daemon) Routes() []router.Route { return d.table.Load().Routes() }

// Problems returns the config and rebuild problems of the last rebuild. The
// slice is always non-nil so the API can serve an empty JSON array.
func (d *Daemon) Problems() []string {
	p := d.problems.Load()
	if p == nil {
		return []string{}
	}
	return append([]string{}, (*p)...)
}

// Rebuild recomputes the table from the current config and processes.
func (d *Daemon) Rebuild() error { return d.rebuild() }

// Resolve maps a filesystem path to the project and worktree it belongs to.
// It picks the project with the most specific directory: a monorepo subdir
// beats the whole repo, and a deeper declared dir beats its parent.
func (d *Daemon) Resolve(path string) (Instance, error) {
	if !filepath.IsAbs(path) {
		return Instance{}, errorf(CodeInvalidPath, "path must be absolute: %s", path)
	}
	store, _, err := config.LoadDir(d.cfgDir)
	if err != nil {
		return Instance{}, errorf(CodeConfigInvalid, "%v", err)
	}

	wt, wtErr := worktree.Resolve(path)
	if wtErr != nil && !errors.Is(wtErr, worktree.ErrNotRepo) {
		return Instance{}, wtErr
	}
	inRepo := wtErr == nil && wt.Root != "" && wt.Path != ""

	type match struct {
		project config.Project
		wt      worktree.Info
		score   int
	}
	var matches []match
	for _, id := range store.IDs() {
		p := store.Projects[id]
		if inRepo {
			if sameDir(p.Dir, wt.Root) {
				matches = append(matches, match{p, wt, 0})
				continue
			}
			if !isUnder(p.Dir, wt.Root) {
				continue
			}
			rel, err := filepath.Rel(cleanReal(wt.Root), cleanReal(p.Dir))
			if err != nil || rel == "." {
				continue
			}
			target := filepath.Join(wt.Path, rel)
			if sameDir(path, target) || isUnder(path, target) {
				matches = append(matches, match{p, wt, len(rel)})
			}
			continue
		}
		if sameDir(p.Dir, path) || isUnder(path, p.Dir) {
			// A synthetic base worktree rooted and pathed at the project.
			synthetic := worktree.Info{Path: p.Dir, Root: p.Dir, Base: true}
			matches = append(matches, match{p, synthetic, len(cleanReal(p.Dir))})
		}
	}

	if len(store.Projects) == 0 {
		return Instance{}, errorf(CodeConfigInvalid, "no projects declared in %s", d.cfgDir)
	}
	if len(matches) == 0 {
		return Instance{}, errorf(CodeNotInProject, "no declared project contains %s", path)
	}

	best := matches[0].score
	for _, m := range matches[1:] {
		if m.score > best {
			best = m.score
		}
	}
	var chosen []match
	for _, m := range matches {
		if m.score == best {
			chosen = append(chosen, m)
		}
	}
	if len(chosen) > 1 {
		ids := make([]string, 0, len(chosen))
		for _, m := range chosen {
			ids = append(ids, m.project.ID)
		}
		sort.Strings(ids)
		return Instance{}, errorf(CodeAmbiguousProject, "ambiguous project for %s: %s", path, strings.Join(ids, ", "))
	}
	return d.instance(chosen[0].project, chosen[0].wt, states(d.mgr.List())), nil
}

// How long Up waits for services and how often it probes while waiting.
const (
	// DefaultUpWait is the wait applied by Up when the caller passes none.
	DefaultUpWait = 20 * time.Second
	maxUpWait     = 55 * time.Second
	upWaitPoll    = 250 * time.Millisecond
	upRetryAfter  = 2000
)

// upTarget is one managed service UpWait polls after starting: its supervisor
// key, service id and the per-service wait cap from config (0 means none).
type upTarget struct {
	key     string
	service string
	cap     time.Duration
}

// Up starts the requested services (all managed ones by default) and waits up
// to the default budget for them to become ready.
func (d *Daemon) Up(path string, only []string) (Instance, error) {
	return d.UpWait(path, only, DefaultUpWait)
}

// UpWait starts the requested services, rebuilds the route table and waits up
// to wait for every requested managed service to reach up or exited. The
// per-instance lock is released before polling: the probes only read state, so
// a concurrent Down is never blocked behind the wait. A service still starting
// comes back with RetryAfterMS set.
func (d *Daemon) UpWait(path string, only []string, wait time.Duration) (Instance, error) {
	inst, err := d.Resolve(path)
	if err != nil {
		return Instance{}, err
	}

	targets, err := d.startInstance(inst, only)
	if err != nil {
		return Instance{}, err
	}

	deadline := time.Now().Add(wait)
	d.waitReady(targets, deadline)

	out, err := d.Resolve(path)
	if err != nil {
		return Instance{}, err
	}
	if anyStarting(out, targets) {
		out.RetryAfterMS = upRetryAfter
	}
	return out, nil
}

// startInstance holds the per-instance lock while it starts services and
// rebuilds, and returns the services UpWait must poll.
func (d *Daemon) startInstance(inst Instance, only []string) ([]upTarget, error) {
	unlock := d.lockInstance(inst.Project, inst.Worktree)
	defer unlock()

	store, _, err := config.LoadDir(d.cfgDir)
	if err != nil {
		return nil, errorf(CodeConfigInvalid, "%v", err)
	}
	p, ok := store.Projects[inst.Project]
	if !ok {
		return nil, errorf(CodeConfigInvalid, "project %q disappeared from config", inst.Project)
	}

	if bad := unknownService(p, only); bad != "" {
		return nil, errorf(CodeUnknownService, "unknown service %q in %s", bad, p.ID)
	}

	for _, s := range p.Services {
		if s.Compose == "" || !wanted(only, s.ID) {
			continue
		}
		if err := d.composeUp(p, s); err != nil {
			return nil, err
		}
		d.addDockerUser(inst.Project, inst.Worktree)
	}

	targets := make([]upTarget, 0, len(p.Services))
	for _, s := range p.Services {
		if s.Cmd == "" || !wanted(only, s.ID) {
			continue
		}
		dir := inst.Dir
		if s.Dir != "" {
			dir = filepath.Join(inst.Dir, s.Dir)
		}
		if !worktree.DirExists(dir) {
			return nil, errorf(CodeStartFailed, "service %q: directory %s does not exist", s.ID, dir)
		}
		k := key(inst.Project, inst.Worktree, s.ID)
		_, err := d.mgr.Up(supervisor.Spec{
			Key:       k,
			Project:   inst.Project,
			Worktree:  inst.Worktree,
			Service:   s.ID,
			Cmd:       s.Cmd,
			Dir:       dir,
			HealthURL: s.Health,
			Port:      s.Port,
		})
		if err != nil {
			return nil, errorf(CodeStartFailed, "service %q: %w", s.ID, err)
		}
		targets = append(targets, upTarget{key: k, service: s.ID, cap: time.Duration(s.Wait) * time.Second})
	}

	if err := d.rebuild(); err != nil {
		return nil, err
	}
	return targets, nil
}

// waitReady polls the started services until each is up or exited, until a
// service's own wait cap passes, or until the deadline. Probes go through
// Manager.List, which runs them outside its lock.
func (d *Daemon) waitReady(targets []upTarget, deadline time.Time) {
	if len(targets) == 0 {
		return
	}
	// Cap each service at its config wait when that is smaller than the
	// caller's budget; a zero cap leaves the caller's budget in charge.
	caps := make([]time.Time, len(targets))
	start := time.Now()
	for i, t := range targets {
		caps[i] = deadline
		if t.cap > 0 {
			if own := start.Add(t.cap); own.Before(caps[i]) {
				caps[i] = own
			}
		}
	}

	keys := make([]string, len(targets))
	for i, t := range targets {
		keys[i] = t.key
	}
	for {
		now := time.Now()
		live := make(map[string]string, len(targets))
		for _, st := range d.mgr.Statuses(keys) {
			live[st.Key] = st.State
		}
		pending := false
		for i, t := range targets {
			state, known := live[t.key]
			if known && (state == "up" || state == "exited") {
				continue
			}
			if now.After(caps[i]) || now.After(deadline) {
				continue
			}
			pending = true
		}
		if !pending {
			return
		}
		time.Sleep(upWaitPoll)
	}
}

// anyStarting reports whether a polled service is still starting in inst.
func anyStarting(inst Instance, targets []upTarget) bool {
	wantedIDs := make(map[string]bool, len(targets))
	for _, t := range targets {
		wantedIDs[t.service] = true
	}
	for _, sv := range inst.Services {
		if wantedIDs[sv.ID] && sv.State == "starting" {
			return true
		}
	}
	return false
}

// Down stops every managed service of the instance and rebuilds routes. The
// notice explains when the shared database was deliberately left running, so
// the CLI can show it instead of writing it to the daemon log.
func (d *Daemon) Down(path string) (string, error) {
	inst, err := d.Resolve(path)
	if err != nil {
		return "", err
	}
	return d.downInstance(inst)
}

// downInstance stops one already-resolved instance. It is separate from Down
// so callers that hold a worktree tag (Up started it, for example) can test the
// docker user bookkeeping without a git checkout.
func (d *Daemon) downInstance(inst Instance) (string, error) {
	unlock := d.lockInstance(inst.Project, inst.Worktree)
	defer unlock()

	if err := d.mgr.DownAll(key(inst.Project, inst.Worktree, "")); err != nil {
		return "", err
	}
	// The processes are stopped, so this instance no longer uses the compose
	// stack. Drop the claim before the later steps: if loading the config fails,
	// the last remaining instance's Down must still be able to stop the stack.
	d.removeDockerUser(inst.Project, inst.Worktree)

	notice := ""
	store, _, err := config.LoadDir(d.cfgDir)
	if err != nil {
		return "", errorf(CodeConfigInvalid, "%v", err)
	}
	if p, ok := store.Projects[inst.Project]; ok {
		if keep, owner := d.keepDocker(inst.Project, inst.Worktree); keep {
			notice = "docker left running: " + owner + " still uses it"
		} else {
			for _, s := range p.Services {
				if s.Compose == "" {
					continue
				}
				if err := d.composeDown(p, s); err != nil {
					return "", err
				}
			}
		}
	}
	return notice, d.rebuild()
}

// DownAll stops every managed process across every project and worktree, then
// rebuilds the routes. Daemon shutdown leaves children running so the next
// daemon adopts them; this is the one explicit full stop.
func (d *Daemon) DownAll() error {
	if err := d.mgr.DownEverything(); err != nil {
		return err
	}
	return d.rebuild()
}

// Logs returns the last lines of one service log.
func (d *Daemon) Logs(path, service string, lines int) (string, error) {
	inst, err := d.Resolve(path)
	if err != nil {
		return "", err
	}
	k := key(inst.Project, inst.Worktree, service)
	logPath, ok := d.mgr.LogPath(k)
	if !ok {
		return "", errorf(CodeServiceNotRunning, "%s is not running", k)
	}
	return tail(logPath, lines)
}

// rebuild recomputes the route table from live processes plus external
// services. Only a service that can answer gets a route: advertising a URL
// nothing serves is worse than a 404.
func (d *Daemon) rebuild() error {
	// Holding the lock for compute plus Store means a slower older rebuild can
	// never overwrite a newer table with a stale one.
	d.rebuildMu.Lock()
	defer d.rebuildMu.Unlock()

	store, problems, err := config.LoadDir(d.cfgDir)
	if err != nil {
		return errorf(CodeConfigInvalid, "%v", err)
	}

	live := states(d.mgr.List())
	byRoute := map[string]router.Route{}
	routes := make([]router.Route, 0)

	// add validates a route before it joins the table. A bad target or a
	// host+path already claimed is a problem, not a reason to drop the whole
	// table: the processes are already running by the time it is rebuilt.
	add := func(r router.Route) {
		host := router.NormalizeHost(r.Host)
		target, err := url.Parse(strings.TrimSuffix(r.Target, "/"))
		if err != nil || target.Scheme == "" || target.Host == "" {
			problems = append(problems, fmt.Errorf("host %s: invalid target %q", r.Host, r.Target))
			return
		}
		k := host + "\x00" + r.Path
		if first, taken := byRoute[k]; taken {
			problems = append(problems, fmt.Errorf("route %s%s is claimed by %s and %s", host, r.Path, routeOwner(first), routeOwner(r)))
			return
		}
		r.Host = host
		byRoute[k] = r
		routes = append(routes, r)
	}

	for _, id := range store.IDs() {
		p := store.Projects[id]
		for _, wt := range worktreesFor(p) {
			inst := d.instance(p, wt, live)
			views := make(map[string]*ServiceView, len(inst.Services))
			for i := range inst.Services {
				views[inst.Services[i].ID] = &inst.Services[i]
			}
			var root *ServiceView
			for i := range inst.Services {
				sv := &inst.Services[i]
				if sv.Target == "" {
					continue
				}
				add(router.Route{
					Host:     hostFor(sv.ID, wt.Tag, p.ID),
					Target:   sv.Target,
					Project:  p.ID,
					Service:  sv.ID,
					Worktree: wt.Tag,
				})
				if sv.Open && root == nil {
					root = sv
				}
			}
			// Path routes need both ends up: an owner without a target is not
			// running, and a target without one is simply not started yet.
			for _, s := range p.Services {
				owner := views[s.ID]
				if owner == nil || owner.Target == "" {
					continue
				}
				for _, pr := range s.Routes {
					target := views[pr.Service]
					if target == nil || target.Target == "" {
						problems = append(problems, fmt.Errorf(
							"path %s%s → %s is not running",
							hostFor(s.ID, wt.Tag, p.ID), pr.Path, pr.Service))
						continue
					}
					route := router.Route{
						Host:        hostFor(s.ID, wt.Tag, p.ID),
						Path:        pr.Path,
						StripPrefix: pr.StripPrefix,
						Target:      target.Target,
						Project:     p.ID,
						Service:     target.ID,
						Worktree:    wt.Tag,
					}
					add(route)
					if root != nil && root.ID == s.ID {
						route.Host = hostFor("", wt.Tag, p.ID)
						add(route)
					}
				}
			}
			if root != nil {
				add(router.Route{
					Host:     hostFor("", wt.Tag, p.ID),
					Target:   root.Target,
					Project:  p.ID,
					Service:  root.ID,
					Worktree: wt.Tag,
				})
			}
		}
	}

	table, err := router.NewTable(routes)
	if err != nil {
		return err
	}
	d.table.Store(table)
	out := make([]string, 0, len(problems))
	for _, p := range problems {
		out = append(out, p.Error())
	}
	d.problems.Store(&out)
	return nil
}

// routeOwner names a route in a conflict problem.
func routeOwner(r router.Route) string {
	return r.Project + "/" + r.Worktree + "/" + r.Service
}

func (d *Daemon) instance(p config.Project, wt worktree.Info, states map[string]supervisor.Status) Instance {
	dir := wt.Path
	if rel := projectRel(p, wt); rel != "" {
		dir = filepath.Join(wt.Path, rel)
	}
	inst := Instance{
		Project:  p.ID,
		Name:     p.Name,
		Worktree: wt.Tag,
		Branch:   wt.Branch,
		Dir:      dir,
		Repo:     p.Dir,
	}

	for _, s := range p.Services {
		sv := ServiceView{ID: s.ID, Label: s.Label, Managed: s.Cmd != "" || s.Compose != "", Open: s.Open}

		switch {
		case s.Cmd != "":
			if st, ok := states[key(p.ID, wt.Tag, s.ID)]; ok {
				sv.Port = st.Port
				sv.State = st.State
				if st.State != "exited" {
					sv.Target = loopback(st.Port)
				}
			} else {
				sv.State = "down"
			}
		case s.Compose != "":
			sv.Port = s.Port
			if d.composeRunning(p, s) {
				sv.State = "up"
				if s.URL != "" {
					sv.Target = strings.TrimRight(s.URL, "/")
				}
			} else {
				sv.State = "down"
			}
		case s.URL != "":
			sv.State = "external"
			sv.Target = strings.TrimRight(s.URL, "/")
			sv.Port = s.Port
		default:
			sv.State = "declared"
			sv.Port = s.Port
		}

		if sv.Target != "" {
			sv.URL = publicURL(hostFor(s.ID, wt.Tag, p.ID), d.proxyPort)
		}
		if s.Open && sv.URL != "" {
			inst.URL = publicURL(hostFor("", wt.Tag, p.ID), d.proxyPort)
		}
		inst.Services = append(inst.Services, sv)
	}

	if inst.URL == "" {
		for _, sv := range inst.Services {
			if sv.URL != "" {
				inst.URL = sv.URL
				break
			}
		}
	}
	inst.Tasks = tasksFor(p)
	return inst
}

// states indexes every known process, including the ones that already exited:
// "down" and "exited" mean different things to whoever is debugging.
func states(all []supervisor.Status) map[string]supervisor.Status {
	out := make(map[string]supervisor.Status, len(all))
	for _, st := range all {
		out[st.Key] = st
	}
	return out
}

// unknownService returns the first requested id that the project does not
// declare, or "". An empty only list asks for every service.
func unknownService(p config.Project, only []string) string {
	for _, id := range only {
		found := false
		for _, s := range p.Services {
			if s.ID == id {
				found = true
				break
			}
		}
		if !found {
			return id
		}
	}
	return ""
}

func wanted(only []string, id string) bool {
	if len(only) == 0 {
		return true
	}
	for _, o := range only {
		if o == id {
			return true
		}
	}
	return false
}

func worktreesFor(p config.Project) []worktree.Info {
	if list, err := worktree.List(p.Dir); err == nil && len(list) > 0 {
		return list
	}
	return []worktree.Info{{Path: p.Dir, Base: true}}
}

func key(project, tag, service string) string {
	return project + "/" + tag + "/" + service
}

func hostFor(service, tag, project string) string {
	return router.Host(service, tag, project)
}

func loopback(port int) string {
	return "http://127.0.0.1:" + strconv.Itoa(port)
}

func publicURL(host string, port int) string {
	if port == 80 {
		return "http://" + host
	}
	return "http://" + host + ":" + strconv.Itoa(port)
}

// projectRel is the monorepo subdirectory of p inside the worktree root, or ""
// when p covers the whole repo (or is not a repo at all).
func projectRel(p config.Project, wt worktree.Info) string {
	if wt.Root == "" || wt.Path == "" {
		return ""
	}
	rel, err := filepath.Rel(cleanReal(wt.Root), cleanReal(p.Dir))
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return ""
	}
	return rel
}

func sameDir(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	return cleanReal(a) == cleanReal(b)
}

func cleanReal(p string) string {
	if real, err := filepath.EvalSymlinks(p); err == nil {
		p = real
	}
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	return filepath.Clean(p)
}

func isUnder(path, dir string) bool {
	rel, err := filepath.Rel(cleanReal(dir), cleanReal(path))
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func tail(path string, lines int) (string, error) {
	if lines <= 0 {
		lines = 80
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()

	var ring []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		ring = append(ring, sc.Text())
		if len(ring) > lines {
			ring = ring[1:]
		}
	}
	return strings.Join(ring, "\n"), sc.Err()
}

// --- HTTP API -------------------------------------------------------------

// API serves the JSON control plane over a unix socket.
func (d *Daemon) API() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, r *http.Request) {
		// The config dir and port are part of the identity: a client that
		// asked for a different config must not be silently served by this
		// daemon.
		d.mu.Lock()
		bind := d.bind
		startedAt := d.startedAt
		d.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":         true,
			"config":     d.cfgDir,
			"port":       d.proxyPort,
			"bind":       bind,
			"pid":        os.Getpid(),
			"started_at": startedAt.UTC().Format(time.RFC3339),
		})
	})

	mux.HandleFunc("GET /api/resolve", func(w http.ResponseWriter, r *http.Request) {
		path, err := d.pathFrom(r)
		if err != nil {
			writeErr(w, err)
			return
		}
		inst, err := d.Resolve(path)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, inst)
	})

	mux.HandleFunc("GET /api/instances", func(w http.ResponseWriter, r *http.Request) {
		store, _, err := config.LoadDir(d.cfgDir)
		if err != nil {
			writeErr(w, err)
			return
		}
		live := states(d.mgr.List())
		var out []Instance
		for _, id := range store.IDs() {
			p := store.Projects[id]
			for _, wt := range worktreesFor(p) {
				out = append(out, d.instance(p, wt, live))
			}
		}
		writeJSON(w, http.StatusOK, out)
	})

	mux.HandleFunc("POST /api/up", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Path     string   `json:"path"`
			Services []string `json:"services"`
			WaitMS   *int     `json:"wait_ms"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeErr(w, errorf(CodeInvalidArguments, "invalid request body: %v", err))
			return
		}
		if body.Path == "" {
			writeErr(w, errorf(CodeInvalidArguments, "missing path"))
			return
		}
		wait := DefaultUpWait
		if body.WaitMS != nil {
			wait = upWait(*body.WaitMS)
		}
		inst, err := d.UpWait(body.Path, body.Services, wait)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, inst)
	})

	mux.HandleFunc("POST /api/down", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Path string `json:"path"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeErr(w, errorf(CodeInvalidArguments, "invalid request body: %v", err))
			return
		}
		if body.Path == "" {
			writeErr(w, errorf(CodeInvalidArguments, "missing path"))
			return
		}
		notice, err := d.Down(body.Path)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "notice": notice})
	})

	mux.HandleFunc("POST /api/down-all", func(w http.ResponseWriter, r *http.Request) {
		stopped := 0
		for _, st := range d.mgr.List() {
			if st.State != "exited" {
				stopped++
			}
		}
		if err := d.DownAll(); err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"stopped": stopped})
	})

	mux.HandleFunc("GET /api/logs", func(w http.ResponseWriter, r *http.Request) {
		path, err := d.pathFrom(r)
		if err != nil {
			writeErr(w, err)
			return
		}
		lines, _ := strconv.Atoi(r.URL.Query().Get("lines"))
		out, err := d.Logs(path, r.URL.Query().Get("service"), lines)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"log": out})
	})

	mux.HandleFunc("GET /api/routes", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, d.Routes())
	})

	mux.HandleFunc("GET /api/problems", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, d.Problems())
	})

	mux.HandleFunc("POST /api/task", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Path   string `json:"path"`
			ID     string `json:"id"`
			WaitMS *int   `json:"wait_ms"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeErr(w, errorf(CodeInvalidArguments, "invalid request body: %v", err))
			return
		}
		if body.Path == "" || body.ID == "" {
			writeErr(w, errorf(CodeInvalidArguments, "missing path and id"))
			return
		}
		wait := 30 * time.Second
		if body.WaitMS != nil {
			wait = taskWait(*body.WaitMS)
		}
		job, err := d.StartTask(body.Path, body.ID, 10*time.Minute)
		if err != nil {
			writeErr(w, err)
			return
		}
		res, err := d.WaitTask(job, wait)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, res)
	})

	mux.HandleFunc("GET /api/task/status", func(w http.ResponseWriter, r *http.Request) {
		job := r.URL.Query().Get("job")
		if job == "" {
			writeErr(w, errorf(CodeInvalidArguments, "missing job"))
			return
		}
		wait := 30 * time.Second
		if raw := r.URL.Query().Get("wait_ms"); raw != "" {
			ms, _ := strconv.Atoi(raw)
			wait = taskWait(ms)
		}
		res, err := d.WaitTask(job, wait)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, res)
	})

	mux.HandleFunc("POST /api/task/cancel", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Job string `json:"job"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeErr(w, errorf(CodeInvalidArguments, "invalid request body: %v", err))
			return
		}
		if body.Job == "" {
			writeErr(w, errorf(CodeInvalidArguments, "missing job"))
			return
		}
		res, err := d.CancelTask(body.Job)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, res)
	})

	return mux
}

// upWait clamps a client-supplied up wait in milliseconds to [0, 55 s], always
// below the client's 120 s timeout.
func upWait(ms int) time.Duration {
	if ms < 0 {
		ms = 0
	}
	if ms > int(maxUpWait/time.Millisecond) {
		ms = int(maxUpWait / time.Millisecond)
	}
	return time.Duration(ms) * time.Millisecond
}

// taskWait clamps a client-supplied wait in milliseconds to [0, 60 s], keeping
// the HTTP wait below the client's 120 s timeout.
func taskWait(ms int) time.Duration {
	if ms < 0 {
		ms = 0
	}
	if ms > 60000 {
		ms = 60000
	}
	return time.Duration(ms) * time.Millisecond
}

func (d *Daemon) pathFrom(r *http.Request) (string, error) {
	if p := r.URL.Query().Get("path"); p != "" {
		return p, nil
	}
	return os.Getwd()
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
