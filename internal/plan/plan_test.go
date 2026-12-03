package plan

import (
	"os"
	"path/filepath"
	"testing"

	"devstack/internal/config"
)

func writeTempConfig(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	return dir
}

// fixture mirrors the real ~/.config/devstack/meperpos.json shape, including
// fields the router does not use, to prove nothing is dropped or misread.
const fixture = `{
  "name": "MeperPOS",
  "dir": "/tmp/MeperPOS",
  "services": [
    {"id": "db", "label": "postgres", "type": "docker", "compose": "backend/docker-compose.yml", "container": "postgres-db", "port": 5434, "wait": 60},
    {"id": "api", "label": "backend", "dir": "backend", "cmd": "npm run start:dev -- --port {port}", "port": 3004, "url": "http://localhost:3004", "health": "http://localhost:3004/api/health", "wait": 180},
    {"id": "web", "label": "frontend", "dir": "frontend", "cmd": "npm run dev -- --port {port}", "port": 3003, "url": "http://localhost:3003", "health": "http://localhost:3003", "wait": 120, "open": true}
  ],
  "tasks": [{"id": "seed", "cmd": "npm run seed", "needs": ["db"]}]
}`

func project(t *testing.T) config.Project {
	t.Helper()
	src, problems, err := config.LoadDir(writeTempConfig(t, map[string]string{"meperpos.json": fixture}))
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if len(problems) != 0 {
		t.Fatalf("unexpected problems: %v", problems)
	}
	return src.Projects["meperpos"]
}

func TestBuildRoutesPerProjectAndService(t *testing.T) {
	routes := Build([]config.Project{project(t)}, "")

	byHost := map[string]string{}
	for _, r := range routes {
		byHost[r.Host] = r.Target
	}

	want := map[string]string{
		// "web" is flagged open, so it owns the bare project hostname.
		"meperpos.localhost":     "http://localhost:3003",
		"web.meperpos.localhost": "http://localhost:3003",
		"api.meperpos.localhost": "http://localhost:3004",
		"db.meperpos.localhost":  "http://127.0.0.1:5434", // no url: falls back to the port
	}
	for host, target := range want {
		if got := byHost[host]; got != target {
			t.Errorf("route %q = %q, want %q", host, got, target)
		}
	}
	if len(routes) != 4 {
		t.Errorf("got %d routes, want 4: %+v", len(routes), routes)
	}
}

func TestBuildWorktreeTagGoesBeforeProject(t *testing.T) {
	routes := Build([]config.Project{project(t)}, "fix-login")

	byHost := map[string]string{}
	for _, r := range routes {
		byHost[r.Host] = r.Target
	}

	if got := byHost["fix-login.meperpos.localhost"]; got != "http://localhost:3003" {
		t.Errorf("worktree root route = %q, want http://localhost:3003", got)
	}
	if got := byHost["api.fix-login.meperpos.localhost"]; got != "http://localhost:3004" {
		t.Errorf("worktree service route = %q, want http://localhost:3004", got)
	}
	for _, r := range routes {
		if r.Worktree != "fix-login" {
			t.Errorf("route %q lost the worktree tag", r.Host)
		}
	}
}

func TestBuildSkipsProjectWithoutAddress(t *testing.T) {
	p := config.Project{
		ID:       "empty",
		Name:     "Empty",
		Dir:      "/tmp/empty",
		Services: []config.Service{{ID: "x", Type: "process"}},
	}
	if routes := Build([]config.Project{p}, ""); len(routes) != 0 {
		t.Fatalf("expected no routes, got %+v", routes)
	}
}
