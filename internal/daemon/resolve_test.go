package daemon

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// writeConfig writes files into a fresh config dir.
func writeConfig(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	return dir
}

func gitCmd(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@test",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@test",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// newGitRepo makes a repo with one commit inside its own temp dir and returns
// the repo path; siblings of it are valid worktree locations.
func newGitRepo(t *testing.T) string {
	t.Helper()
	repo := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	gitCmd(t, repo, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitCmd(t, repo, "add", ".")
	gitCmd(t, repo, "commit", "-qm", "init")
	return repo
}

func TestResolveRejectsRelativePath(t *testing.T) {
	d := New(t.TempDir(), 80, t.TempDir())
	t.Cleanup(d.Close)
	_, err := d.Resolve("relative/path")
	if err == nil || !strings.Contains(err.Error(), "must be absolute") {
		t.Fatalf("err = %v, want a must-be-absolute error", err)
	}
}

func TestResolvePicksTheMostSpecificProject(t *testing.T) {
	base := t.TempDir()
	sub := filepath.Join(base, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := writeConfig(t, map[string]string{
		"a.json": `{"name":"A","dir":"` + base + `"}`,
		"b.json": `{"name":"B","dir":"` + sub + `"}`,
	})
	d := New(cfg, 80, t.TempDir())
	t.Cleanup(d.Close)

	inst, err := d.Resolve(filepath.Join(sub, "x"))
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if inst.Project != "b" {
		t.Fatalf("Project = %q, want b (the most specific project)", inst.Project)
	}
}

func TestResolveMonorepoSubdirInAWorktree(t *testing.T) {
	repo := newGitRepo(t)
	mono := filepath.Join(repo, "apps", "web")
	if err := os.MkdirAll(mono, 0o755); err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(filepath.Dir(repo), "repo-feat")
	gitCmd(t, repo, "worktree", "add", "-q", "-b", "feat", wt)
	if err := os.MkdirAll(filepath.Join(wt, "apps", "web"), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := writeConfig(t, map[string]string{
		"p.json": `{"name":"P","dir":"` + mono + `","services":[]}`,
	})
	d := New(cfg, 80, t.TempDir())
	t.Cleanup(d.Close)

	inst, err := d.Resolve(filepath.Join(wt, "apps", "web"))
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if inst.Project != "p" {
		t.Errorf("Project = %q, want p", inst.Project)
	}
	if inst.Worktree != "feat" {
		t.Errorf("Worktree = %q, want feat", inst.Worktree)
	}
	if !sameDir(inst.Dir, filepath.Join(wt, "apps", "web")) {
		t.Errorf("Dir = %q, want %q", inst.Dir, filepath.Join(wt, "apps", "web"))
	}
	if !sameDir(inst.Repo, mono) {
		t.Errorf("Repo = %q, want %q", inst.Repo, mono)
	}
}

func TestResolveAmbiguousProjects(t *testing.T) {
	dir := t.TempDir()
	cfg := writeConfig(t, map[string]string{
		"a.json": `{"name":"A","dir":"` + dir + `"}`,
		"b.json": `{"name":"B","dir":"` + dir + `"}`,
	})
	d := New(cfg, 80, t.TempDir())
	t.Cleanup(d.Close)

	_, err := d.Resolve(dir)
	if err == nil || !strings.Contains(err.Error(), "ambiguous project") {
		t.Fatalf("err = %v, want an ambiguous-project error", err)
	}
	if !strings.Contains(err.Error(), "a, b") {
		t.Fatalf("err = %v, want both ids sorted", err)
	}
}

func TestUpRejectsUnknownService(t *testing.T) {
	d, proj, _ := newServiceDaemon(t)

	_, err := d.Up(proj, []string{"nope"})
	if err == nil || !strings.Contains(err.Error(), `unknown service "nope" in p`) {
		t.Fatalf("err = %v, want an unknown-service error", err)
	}
	if n := len(d.mgr.List()); n != 0 {
		t.Fatalf("started %d services before rejecting the unknown id", n)
	}
}

func TestRebuildKeepsFirstHostAndReportsConflict(t *testing.T) {
	repo := newGitRepo(t)
	gitCmd(t, repo, "worktree", "add", "-q", "-b", "feat", filepath.Join(filepath.Dir(repo), "repo-feat"))

	cfg := writeConfig(t, map[string]string{
		"p.json": `{"name":"P","dir":"` + repo + `","services":[{"id":"feat","url":"http://127.0.0.1:1","open":true}]}`,
	})
	d := New(cfg, 80, t.TempDir())
	t.Cleanup(d.Close)

	if err := d.Rebuild(); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}

	var mention bool
	for _, p := range d.Problems() {
		if strings.Contains(p, "feat.p.localhost") {
			mention = true
		}
	}
	if !mention {
		t.Fatalf("Problems() did not report the host conflict: %v", d.Problems())
	}
	if got := len(d.Routes()); got != 3 {
		t.Fatalf("routes = %d, want 3 (first host kept, second skipped): %+v", got, d.Routes())
	}

	srv := httptest.NewServer(d.API())
	defer srv.Close()
	res, err := http.Get(srv.URL + "/api/problems")
	if err != nil {
		t.Fatalf("GET /api/problems: %v", err)
	}
	defer res.Body.Close()
	var list []string
	if err := json.NewDecoder(res.Body).Decode(&list); err != nil {
		t.Fatalf("decode problems: %v", err)
	}
	var apiMention bool
	for _, p := range list {
		if strings.Contains(p, "feat.p.localhost") {
			apiMention = true
		}
	}
	if !apiMention {
		t.Fatalf("GET /api/problems = %v, want the host conflict", list)
	}
}

func TestRebuildSkipsInvalidTarget(t *testing.T) {
	proj := t.TempDir()
	cfg := writeConfig(t, map[string]string{
		"p.json": `{"name":"P","dir":"` + proj + `","services":[` +
			`{"id":"bad","url":"not a url"},` +
			`{"id":"web","url":"http://127.0.0.1:1"}]}`,
	})
	d := New(cfg, 80, t.TempDir())
	t.Cleanup(d.Close)

	if err := d.Rebuild(); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}

	var mention bool
	for _, p := range d.Problems() {
		if strings.Contains(p, "invalid target") {
			mention = true
		}
	}
	if !mention {
		t.Fatalf("Problems() did not report the invalid target: %v", d.Problems())
	}

	var found bool
	for _, r := range d.Routes() {
		if r.Host == "web.p.localhost" {
			found = true
		}
		if r.Host == "bad.p.localhost" {
			t.Errorf("invalid target was routed: %+v", r)
		}
	}
	if !found {
		t.Fatalf("valid route missing from the table: %+v", d.Routes())
	}
}
