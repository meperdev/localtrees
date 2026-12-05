package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"localtrees/internal/config"
)

// fakeDocker installs a fake `docker` executable on a private PATH. The script
// records every invocation in a file so a test can count probes without ever
// reaching the real docker CLI.
func fakeDocker(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	logPath := filepath.Join(dir, "calls.log")
	script := `#!/bin/sh
echo "$@" >> "$DOCKER_LOG"
case "$*" in
  info) exit 0 ;;
  *" config "*)
    printf '%s' '{"name":"x","services":{"db":{"image":"postgres:15"}}}'
    ;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0o755); err != nil {
		t.Fatalf("write fake docker: %v", err)
	}
	t.Setenv("DOCKER_LOG", logPath)
	t.Setenv("PATH", dir)
	return logPath
}

func countCalls(t *testing.T, logPath, needle string) int {
	t.Helper()
	raw, err := os.ReadFile(logPath)
	if err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		t.Fatalf("read calls log: %v", err)
	}
	n := 0
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.Contains(line, needle) {
			n++
		}
	}
	return n
}

func writeComposeProject(t *testing.T, cfgDir, projDir string, ids ...string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(projDir, "docker-compose.yml"), []byte("services: {}\n"), 0o644); err != nil {
		t.Fatalf("write compose file: %v", err)
	}
	services := make([]string, 0, len(ids))
	for _, id := range ids {
		services = append(services, `{"id":"`+id+`","compose":"docker-compose.yml"}`)
	}
	body := `{"name":"P","dir":"` + projDir + `","services":[` + strings.Join(services, ",") + `]}`
	if err := os.WriteFile(filepath.Join(cfgDir, "p.json"), []byte(body), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
}

// Dashboard polling resolves the same project over and over. Every compose
// service must get its own one-probe-per-window cache entry, so a burst of
// Resolve calls probes each service once instead of once per poll.
func TestProbeCacheAvoidsRepeatedDockerCalls(t *testing.T) {
	logPath := fakeDocker(t)
	proj := t.TempDir()
	cfg := t.TempDir()
	writeComposeProject(t, cfg, proj, "db", "cache")

	d := New(cfg, 80, t.TempDir())
	t.Cleanup(d.Close)
	// Start both services first so both generated compose files exist; then
	// polling Resolve must still probe each service at most once.
	inst := Instance{Project: "p", Worktree: "", Dir: proj}
	if _, err := d.startInstance(inst, []string{"db", "cache"}); err != nil {
		t.Fatalf("start: %v", err)
	}
	for i := 0; i < 10; i++ {
		if _, err := d.Resolve(proj); err != nil {
			t.Fatalf("Resolve %d: %v", i, err)
		}
	}

	// Two services: at most one probe each in the window, not one per poll.
	if got := countCalls(t, logPath, " ps "); got > 2 {
		t.Fatalf("compose probes = %d, want at most one per service (2)", got)
	}
}

// fakeProbeDocker answers `ps` per compose service: db is running, redis is
// not. It also emits a two-service config so each localtrees service selects
// its own container.
func fakeProbeDocker(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	logPath := filepath.Join(dir, "calls.log")
	script := `#!/bin/sh
echo "$@" >> "$DOCKER_LOG"
case "$*" in
  info) exit 0 ;;
  *" config "*)
    printf '%s' '{"services":{"db":{"container_name":"db","image":"x"},"redis":{"container_name":"redis","image":"x"}}}'
    ;;
  *"ps -q db") echo cid-db ;;
  *"ps -q redis") ;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0o755); err != nil {
		t.Fatalf("write fake docker: %v", err)
	}
	t.Setenv("DOCKER_LOG", logPath)
	t.Setenv("PATH", dir)
	return logPath
}

// A compose stack may expose several services (db, redis). The cached probe
// must be per service, not per compose project: db being up must not make redis
// look up within the TTL.
func TestProbeCacheIsPerService(t *testing.T) {
	logPath := fakeProbeDocker(t)
	proj := t.TempDir()
	cfg := t.TempDir()
	body := `{"name":"P","dir":"` + proj + `","services":[
		{"id":"db","compose":"db.yml","container":"db"},
		{"id":"redis","compose":"redis.yml","container":"redis"}
	]}`
	if err := os.WriteFile(filepath.Join(cfg, "p.json"), []byte(body), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	if err := os.WriteFile(filepath.Join(proj, "db.yml"), []byte("services: {}\n"), 0o644); err != nil {
		t.Fatalf("write db compose: %v", err)
	}
	if err := os.WriteFile(filepath.Join(proj, "redis.yml"), []byte("services: {}\n"), 0o644); err != nil {
		t.Fatalf("write redis compose: %v", err)
	}

	d := New(cfg, 80, t.TempDir())
	t.Cleanup(d.Close)
	inst := Instance{Project: "p", Worktree: "", Dir: proj}
	if _, err := d.startInstance(inst, []string{"db", "redis"}); err != nil {
		t.Fatalf("start: %v", err)
	}
	store, _, err := config.LoadDir(cfg)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	p := store.Projects["p"]
	var dbSvc, redisSvc config.Service
	for _, s := range p.Services {
		switch s.ID {
		case "db":
			dbSvc = s
		case "redis":
			redisSvc = s
		}
	}

	if !d.composeRunning(p, dbSvc) {
		t.Fatal("db reported down, want up")
	}
	if d.composeRunning(p, redisSvc) {
		t.Fatal("redis reported up, want down: it inherited db's cached probe")
	}

	for _, service := range []string{"db", "redis"} {
		if got := countCalls(t, logPath, "ps -q "+service); got > 1 {
			t.Fatalf("%s probes = %d, want at most 1 in the cache window", service, got)
		}
	}
}

// Down of one instance must not stop a compose stack that another instance of
// the same project registered as its user. The second Down is the one that
// stops it.
func TestDownKeepsComposeWhileAnotherInstanceUsesIt(t *testing.T) {
	logPath := fakeDocker(t)
	proj := t.TempDir()
	cfg := t.TempDir()
	writeComposeProject(t, cfg, proj, "db")

	d := New(cfg, 80, t.TempDir())
	t.Cleanup(d.Close)
	store, _, err := config.LoadDir(cfg)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	p := store.Projects["p"]

	instA := Instance{Project: p.ID, Worktree: "a", Dir: proj}
	instB := Instance{Project: p.ID, Worktree: "b", Dir: proj}
	if _, err := d.startInstance(instA, []string{"db"}); err != nil {
		t.Fatalf("start A: %v", err)
	}
	if _, err := d.startInstance(instB, []string{"db"}); err != nil {
		t.Fatalf("start B: %v", err)
	}

	notice, err := d.downInstance(instA)
	if err != nil {
		t.Fatalf("down A: %v", err)
	}
	if notice == "" {
		t.Fatal("down A returned no notice, want the shared docker explanation")
	}
	if got := countCalls(t, logPath, " down"); got != 0 {
		t.Fatalf("compose down after down A = %d, want 0 while B still uses it", got)
	}

	notice, err = d.downInstance(instB)
	if err != nil {
		t.Fatalf("down B: %v", err)
	}
	if notice != "" {
		t.Fatalf("down B notice = %q, want none: it was the last user", notice)
	}
	if got := countCalls(t, logPath, " down"); got != 1 {
		t.Fatalf("compose down after down B = %d, want 1", got)
	}
}

func shrinkDuration(t *testing.T, target *time.Duration, d time.Duration) {
	t.Helper()
	old := *target
	*target = d
	t.Cleanup(func() { *target = old })
}

// The probe cache must expire after dockerProbeTTL; shrink it instead of
// waiting on the real five seconds.
func TestProbeCacheExpires(t *testing.T) {
	logPath := fakeProbeDocker(t)
	shrinkDuration(t, &dockerProbeTTL, 50*time.Millisecond)
	proj := t.TempDir()
	cfg := t.TempDir()
	body := `{"name":"P","dir":"` + proj + `","services":[
		{"id":"db","compose":"docker-compose.yml","container":"db"}
	]}`
	if err := os.WriteFile(filepath.Join(cfg, "p.json"), []byte(body), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	d := New(cfg, 80, t.TempDir())
	t.Cleanup(d.Close)
	inst := Instance{Project: "p", Worktree: "", Dir: proj}
	if _, err := d.startInstance(inst, []string{"db"}); err != nil {
		t.Fatalf("start: %v", err)
	}
	store, _, err := config.LoadDir(cfg)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	p := store.Projects["p"]
	db := p.Services[0]

	if !d.composeRunning(p, db) {
		t.Fatal("db reported down, want up")
	}
	_ = d.composeRunning(p, db) // cached
	if got := countCalls(t, logPath, "ps -q db"); got != 1 {
		t.Fatalf("probes inside the window = %d, want 1", got)
	}
	time.Sleep(2 * dockerProbeTTL)
	_ = d.composeRunning(p, db)
	if got := countCalls(t, logPath, "ps -q db"); got != 2 {
		t.Fatalf("probes after expiry = %d, want 2", got)
	}
}

// Once the supervisor processes are stopped the instance no longer uses the
// compose stack, so its claim is dropped even when the later config load fails.
// The last remaining user's Down can then stop the shared stack.
func TestDownDropsClaimWhenConfigLoadFailsAfterStop(t *testing.T) {
	logPath := fakeDocker(t)
	proj := t.TempDir()
	cfg := t.TempDir()
	writeComposeProject(t, cfg, proj, "db")

	d := New(cfg, 80, t.TempDir())
	t.Cleanup(d.Close)
	store, _, err := config.LoadDir(cfg)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	p := store.Projects["p"]
	instA := Instance{Project: p.ID, Worktree: "a", Dir: proj}
	instB := Instance{Project: p.ID, Worktree: "b", Dir: proj}
	if _, err := d.startInstance(instA, []string{"db"}); err != nil {
		t.Fatalf("start A: %v", err)
	}
	if _, err := d.startInstance(instB, []string{"db"}); err != nil {
		t.Fatalf("start B: %v", err)
	}

	gone := cfg + ".gone"
	if err := os.Rename(cfg, gone); err != nil {
		t.Fatalf("hide config: %v", err)
	}
	if _, err := d.downInstance(instA); err == nil {
		t.Fatal("down A with no config dir returned nil, want an error")
	}
	if err := os.Rename(gone, cfg); err != nil {
		t.Fatalf("restore config: %v", err)
	}

	notice, err := d.downInstance(instB)
	if err != nil {
		t.Fatalf("down B: %v", err)
	}
	if notice != "" {
		t.Fatalf("down B kept docker (%q); A no longer uses the stack", notice)
	}
	if got := countCalls(t, logPath, " down"); got != 1 {
		t.Fatalf("compose down = %d, want 1 after A's claim was dropped", got)
	}
}
