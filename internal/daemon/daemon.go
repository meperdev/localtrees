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
	"os"
	"path/filepath"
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
}

// Daemon holds the runtime state.
type Daemon struct {
	cfgDir      string
	proxyPort   int
	runtimeDir  string
	mgr         *supervisor.Manager
	docker      *docker.Client
	mu          sync.Mutex
	dockerCache map[string]dockerProbe
	table       atomic.Pointer[router.Table]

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
		runtimeDir:  runtimeDir,
		mgr:         supervisor.New(ports.New(runtimeDir), filepath.Join(runtimeDir, "logs")),
		docker:      docker.Detect(),
		dockerCache: map[string]dockerProbe{},
		instMu:      map[string]*sync.Mutex{},
		jobs:        map[string]*job{},
	}
	d.table.Store(emptyTable())
	return d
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

// Rebuild recomputes the table from the current config and processes.
func (d *Daemon) Rebuild() error { return d.rebuild() }

// Resolve maps a filesystem path to the project and worktree it belongs to.
func (d *Daemon) Resolve(path string) (Instance, error) {
	store, _, err := config.LoadDir(d.cfgDir)
	if err != nil {
		return Instance{}, err
	}

	wt, wtErr := worktree.Resolve(path)
	if wtErr != nil && !errors.Is(wtErr, worktree.ErrNotRepo) {
		return Instance{}, wtErr
	}

	for _, id := range store.IDs() {
		p := store.Projects[id]
		if wtErr == nil {
			if sameDir(p.Dir, wt.Root) {
				return d.instance(p, wt, states(d.mgr.List())), nil
			}
			continue
		}
		if sameDir(p.Dir, path) || isUnder(path, p.Dir) {
			return d.instance(p, worktree.Info{Path: p.Dir, Base: true}, states(d.mgr.List())), nil
		}
	}

	if len(store.Projects) == 0 {
		return Instance{}, fmt.Errorf("no hay proyectos declarados en %s", d.cfgDir)
	}
	return Instance{}, fmt.Errorf("ningún proyecto declarado contiene %s", path)
}

// Up starts the requested services (all managed ones by default) and rebuilds
// the route table.
func (d *Daemon) Up(path string, only []string) (Instance, error) {
	inst, err := d.Resolve(path)
	if err != nil {
		return Instance{}, err
	}

	unlock := d.lockInstance(inst.Project, inst.Worktree)
	defer unlock()

	store, _, err := config.LoadDir(d.cfgDir)
	if err != nil {
		return Instance{}, err
	}
	p, ok := store.Projects[inst.Project]
	if !ok {
		return Instance{}, fmt.Errorf("proyecto %q desapareció de la config", inst.Project)
	}

	for _, s := range p.Services {
		if s.Compose == "" || !wanted(only, s.ID) {
			continue
		}
		if err := d.composeUp(p, s); err != nil {
			return Instance{}, err
		}
	}

	for _, s := range p.Services {
		if s.Cmd == "" || !wanted(only, s.ID) {
			continue
		}
		dir := inst.Dir
		if s.Dir != "" {
			dir = filepath.Join(inst.Dir, s.Dir)
		}
		if !worktree.DirExists(dir) {
			return Instance{}, fmt.Errorf("servicio %q: no existe el directorio %s", s.ID, dir)
		}
		_, err := d.mgr.Up(supervisor.Spec{
			Key:       key(inst.Project, inst.Worktree, s.ID),
			Project:   inst.Project,
			Worktree:  inst.Worktree,
			Service:   s.ID,
			Cmd:       s.Cmd,
			Dir:       dir,
			HealthURL: s.Health,
			Port:      s.Port,
		})
		if err != nil {
			return Instance{}, err
		}
	}

	if err := d.rebuild(); err != nil {
		return Instance{}, err
	}
	return d.Resolve(path)
}

// Down stops every managed service of the instance and rebuilds routes. The
// notice explains when the shared database was deliberately left running, so
// the CLI can show it instead of writing it to the daemon log.
func (d *Daemon) Down(path string) (string, error) {
	inst, err := d.Resolve(path)
	if err != nil {
		return "", err
	}

	unlock := d.lockInstance(inst.Project, inst.Worktree)
	defer unlock()

	if err := d.mgr.DownAll(key(inst.Project, inst.Worktree, "")); err != nil {
		return "", err
	}

	notice := ""
	store, _, err := config.LoadDir(d.cfgDir)
	if err != nil {
		return "", err
	}
	if p, ok := store.Projects[inst.Project]; ok {
		if keep, owner := d.keepDocker(inst.Project, inst.Worktree); keep {
			notice = "dejo docker arriba, " + owner + " sigue usándolo"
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

// Logs returns the last lines of one service log.
func (d *Daemon) Logs(path, service string, lines int) (string, error) {
	inst, err := d.Resolve(path)
	if err != nil {
		return "", err
	}
	k := key(inst.Project, inst.Worktree, service)
	logPath, ok := d.mgr.LogPath(k)
	if !ok {
		return "", fmt.Errorf("%s no está corriendo", k)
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

	store, _, err := config.LoadDir(d.cfgDir)
	if err != nil {
		return err
	}

	live := states(d.mgr.List())
	byHost := map[string]router.Route{}

	for _, id := range store.IDs() {
		p := store.Projects[id]
		for _, wt := range worktreesFor(p) {
			inst := d.instance(p, wt, live)
			var root *ServiceView
			for i := range inst.Services {
				sv := &inst.Services[i]
				if sv.Target == "" {
					continue
				}
				host := hostFor(sv.ID, wt.Tag, p.ID)
				byHost[host] = router.Route{
					Host:     host,
					Target:   sv.Target,
					Project:  p.ID,
					Service:  sv.ID,
					Worktree: wt.Tag,
				}
				if sv.Open && root == nil {
					root = sv
				}
			}
			if root != nil {
				host := hostFor("", wt.Tag, p.ID)
				byHost[host] = router.Route{
					Host:     host,
					Target:   root.Target,
					Project:  p.ID,
					Service:  root.ID,
					Worktree: wt.Tag,
				}
			}
		}
	}

	routes := make([]router.Route, 0, len(byHost))
	for _, r := range byHost {
		routes = append(routes, r)
	}
	table, err := router.NewTable(routes)
	if err != nil {
		return err
	}
	d.table.Store(table)
	return nil
}

func (d *Daemon) instance(p config.Project, wt worktree.Info, states map[string]supervisor.Status) Instance {
	inst := Instance{
		Project:  p.ID,
		Name:     p.Name,
		Worktree: wt.Tag,
		Branch:   wt.Branch,
		Dir:      wt.Path,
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
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":     true,
			"config": d.cfgDir,
			"port":   d.proxyPort,
			"pid":    os.Getpid(),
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
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeErr(w, err)
			return
		}
		if body.Path == "" {
			writeErr(w, errors.New("falta path"))
			return
		}
		inst, err := d.Up(body.Path, body.Services)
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
			writeErr(w, err)
			return
		}
		if body.Path == "" {
			writeErr(w, errors.New("falta path"))
			return
		}
		notice, err := d.Down(body.Path)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "notice": notice})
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

	mux.HandleFunc("POST /api/task", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Path   string `json:"path"`
			ID     string `json:"id"`
			WaitMS *int   `json:"wait_ms"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeErr(w, err)
			return
		}
		if body.Path == "" || body.ID == "" {
			writeErr(w, errors.New("faltan path e id"))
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
			writeErr(w, errors.New("falta job"))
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
			writeErr(w, err)
			return
		}
		if body.Job == "" {
			writeErr(w, errors.New("falta job"))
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

func writeErr(w http.ResponseWriter, err error) {
	writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
}
