//go:build unix

package docker

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// fakeDocker installs a fake `docker` executable on a private PATH and returns
// the file where the script records every invocation. The script never reaches
// the real docker CLI.
func fakeDocker(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	logPath := filepath.Join(dir, "calls.log")
	script := "#!/bin/sh\necho \"$@\" >> \"$DOCKER_LOG\"\n" + body
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0o755); err != nil {
		t.Fatalf("write fake docker: %v", err)
	}
	t.Setenv("DOCKER_LOG", logPath)
	t.Setenv("PATH", dir)
	return logPath
}

func shrink(t *testing.T, target *time.Duration, d time.Duration) {
	t.Helper()
	old := *target
	*target = d
	t.Cleanup(func() { *target = old })
}

func decodeJSON(s string) (map[string]any, error) {
	var raw map[string]any
	err := json.Unmarshal([]byte(s), &raw)
	return raw, err
}

// fixture is the shape `docker compose config --format json` emits for the
// real MeperPOS postgres compose, including the explicit container_name and
// the loopback host_ip that localtrees must keep.
const fixture = `{
  "name": "backend",
  "services": {
    "postgres": {
      "image": "postgres:15-alpine",
      "container_name": "postgres-db",
      "ports": [
        {"mode": "ingress", "target": 5432, "published": "5432", "protocol": "tcp", "host_ip": "127.0.0.1"}
      ],
      "volumes": [
        {"type": "volume", "source": "postgres_data", "target": "/var/lib/postgresql/data"}
      ]
    }
  },
  "volumes": {"postgres_data": {"name": "backend_postgres_data"}},
  "networks": {"default": {"name": "backend_default"}}
}`

func decode(t *testing.T) map[string]any {
	t.Helper()
	raw, err := decodeJSON(fixture)
	if err != nil {
		t.Fatalf("decode fixture: %v", err)
	}
	return raw
}

func TestIsolateRewritesIdentityAndPort(t *testing.T) {
	raw := decode(t)

	got, selected, err := Isolate(raw, "localtrees-meperpos", "postgres-db", 5434)
	if err != nil {
		t.Fatalf("Isolate: %v", err)
	}
	if selected != "postgres" {
		t.Fatalf("selected = %q, want postgres", selected)
	}
	if got["name"] != "localtrees-meperpos" {
		t.Errorf("name = %v, want localtrees-meperpos", got["name"])
	}

	svc := got["services"].(map[string]any)["postgres"].(map[string]any)
	if _, ok := svc["container_name"]; ok {
		t.Error("container_name survived: two projects would fight over the name")
	}

	port := svc["ports"].([]any)[0].(map[string]any)
	if port["published"] != "5434" {
		t.Errorf("published = %v, want 5434", port["published"])
	}
	if port["host_ip"] != "127.0.0.1" {
		t.Errorf("host_ip = %v, want the loopback bind preserved", port["host_ip"])
	}
	if port["target"] != float64(5432) {
		t.Errorf("target = %v, want 5432 untouched", port["target"])
	}

	vol := got["volumes"].(map[string]any)["postgres_data"].(map[string]any)
	if vol["name"] != "localtrees-meperpos_postgres_data" {
		t.Errorf("volume name = %v, want it namespaced", vol["name"])
	}
	net := got["networks"].(map[string]any)["default"].(map[string]any)
	if net["name"] != "localtrees-meperpos_default" {
		t.Errorf("network name = %v, want it namespaced", net["name"])
	}
}

// Docker Desktop on macOS publishes every port on 0.0.0.0 unless the compose
// file pins a host IP. The port Isolate rewrites must land on loopback so
// localtrees never exposes a database to the LAN by accident.
func TestIsolatePinsLoopbackOnRewrittenPort(t *testing.T) {
	raw, err := decodeJSON(`{
	  "services": {"db": {"image": "postgres", "ports": [{"target": 5432, "published": "5432"}]}}
	}`)
	if err != nil {
		t.Fatal(err)
	}

	got, _, err := Isolate(raw, "localtrees-p", "", 5434)
	if err != nil {
		t.Fatalf("Isolate: %v", err)
	}
	port := got["services"].(map[string]any)["db"].(map[string]any)["ports"].([]any)[0].(map[string]any)
	if port["published"] != "5434" {
		t.Fatalf("published = %v, want 5434", port["published"])
	}
	if port["host_ip"] != "127.0.0.1" {
		t.Errorf("host_ip = %v, want 127.0.0.1 on a rewritten port", port["host_ip"])
	}
}

// An explicit host IP is the author's choice and must survive Isolate.
func TestIsolateKeepsExplicitHostIP(t *testing.T) {
	raw, err := decodeJSON(`{
	  "services": {"db": {"image": "postgres", "ports": [{"target": 5432, "published": "5432", "host_ip": "0.0.0.0"}]}}
	}`)
	if err != nil {
		t.Fatal(err)
	}

	got, _, err := Isolate(raw, "localtrees-p", "", 5434)
	if err != nil {
		t.Fatalf("Isolate: %v", err)
	}
	port := got["services"].(map[string]any)["db"].(map[string]any)["ports"].([]any)[0].(map[string]any)
	if port["host_ip"] != "0.0.0.0" {
		t.Errorf("host_ip = %v, want the explicit 0.0.0.0 preserved", port["host_ip"])
	}
}

func TestIsolateKeepsExternalResources(t *testing.T) {
	raw, err := decodeJSON(`{
	  "services": {"db": {"image": "x"}},
	  "volumes": {"shared": {"external": true, "name": "shared"}},
	  "networks": {"shared": {"external": true}}
	}`)
	if err != nil {
		t.Fatal(err)
	}

	got, _, err := Isolate(raw, "localtrees-p", "", 0)
	if err != nil {
		t.Fatalf("Isolate: %v", err)
	}
	vol := got["volumes"].(map[string]any)["shared"].(map[string]any)
	if vol["name"] != "shared" {
		t.Errorf("external volume was renamed: %v", vol["name"])
	}
	net := got["networks"].(map[string]any)["shared"].(map[string]any)
	if name, ok := net["name"]; ok && name != "shared" {
		t.Errorf("external network was renamed: %v", name)
	}
}

func TestIsolateRejectsAmbiguousCompose(t *testing.T) {
	raw, err := decodeJSON(`{"services": {"a": {"image": "x"}, "b": {"image": "y"}}}`)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := Isolate(raw, "localtrees-p", "", 0); err == nil {
		t.Fatal("expected an error for a multi-service compose without 'container'")
	}
}

func TestIsolateRejectsUnknownContainer(t *testing.T) {
	raw := decode(t)
	if _, _, err := Isolate(raw, "localtrees-p", "nope", 0); err == nil {
		t.Fatal("expected an error for a container that is not in the compose")
	}
}

func TestComposeProjectName(t *testing.T) {
	cases := map[string]string{
		"meperpos":       "localtrees-meperpos",
		"MeperPOS":       "localtrees-meperpos",
		"meperpos-loans": "localtrees-meperpos-loans",
		"weird id":       "localtrees-weird-id",
		"":               "localtrees-project",
	}
	for in, want := range cases {
		if got := ComposeProjectName(in); got != want {
			t.Errorf("ComposeProjectName(%q) = %q, want %q", in, got, want)
		}
	}
}

// The legacy devstack migration names the old compose project with the same
// sanitizer ComposeProjectName uses, only a different prefix.
func TestComposeProjectNameWithPrefix(t *testing.T) {
	cases := map[string]string{
		"meperpos":       "devstack-meperpos",
		"MeperPOS":       "devstack-meperpos",
		"meperpos-loans": "devstack-meperpos-loans",
		"weird id":       "devstack-weird-id",
		"":               "devstack-project",
	}
	for in, want := range cases {
		if got := composeProjectNameWithPrefix("devstack", in); got != want {
			t.Errorf("composeProjectNameWithPrefix(devstack, %q) = %q, want %q", in, got, want)
		}
	}
}

// VolumeName must be exactly the name Isolate gives the same top-level volume,
// so migrate-volumes can derive its target without re-implementing the rule.
func TestVolumeNameMatchesIsolate(t *testing.T) {
	raw := decode(t)
	project := ComposeProjectName("meperpos")

	got, _, err := Isolate(raw, project, "postgres-db", 5434)
	if err != nil {
		t.Fatalf("Isolate: %v", err)
	}
	isolated := got["volumes"].(map[string]any)["postgres_data"].(map[string]any)["name"]
	if want := VolumeName(project, "postgres_data"); isolated != want {
		t.Fatalf("Isolate named the volume %v, VolumeName says %q", isolated, want)
	}
	if isolated != "localtrees-meperpos_postgres_data" {
		t.Errorf("volume name = %v, want localtrees-meperpos_postgres_data", isolated)
	}
}

// VolumeInUse must count stopped containers too: a stopped stack still holds
// the volume and the migration must refuse to copy into it.
func TestVolumeInUseCountsStopped(t *testing.T) {
	logPath := fakeDocker(t, `case "$1" in
  info) exit 0 ;;
  ps) echo "abc123" ;;
esac
exit 0
`)
	inUse, err := Detect().VolumeInUse("postgres_data")
	if err != nil {
		t.Fatalf("VolumeInUse: %v", err)
	}
	if !inUse {
		t.Fatal("VolumeInUse = false, want true for a mounted volume")
	}
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read calls log: %v", err)
	}
	if !strings.Contains(string(raw), "ps -a -q --filter volume=postgres_data") {
		t.Fatalf("VolumeInUse did not ask for stopped containers:\n%s", raw)
	}
}

// A hung `docker compose ps` must not block the caller forever: the probe
// timeout cancels the child and returns an English error naming the duration.
func TestProbeTimesOut(t *testing.T) {
	shrink(t, &probeTimeout, 200*time.Millisecond)
	pidFile := filepath.Join(t.TempDir(), "pid")
	t.Setenv("DOCKER_PID", pidFile)
	fakeDocker(t, `case "$*" in
  info) exit 0 ;;
  *" ps "*)
    echo $$ > "$DOCKER_PID"
    exec /bin/sleep 30
    ;;
esac
exit 0
`)

	c := Detect()
	start := time.Now()
	_, err := c.Running(t.TempDir(), "gen.json", "localtrees-p", "db")
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("Running returned nil, want a timeout error")
	}
	if !strings.Contains(err.Error(), "timed out after 200ms") {
		t.Fatalf("error = %q, want it to name the probe timeout", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("Running took %s, want it bounded by the probe timeout", elapsed)
	}

	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("read fake pid: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatalf("parse fake pid: %v", err)
	}
	deadline := time.Now().Add(time.Second)
	for {
		if err := syscall.Kill(pid, 0); err == syscall.ESRCH {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("fake docker process %d still alive after the timeout", pid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// `compose up -d` may legitimately run for minutes. It must use the up
// timeout, not the short probe one, so shrink the probe budget and let up
// outlive it.
func TestComposeUpUsesLongTimeout(t *testing.T) {
	shrink(t, &probeTimeout, 50*time.Millisecond)
	fakeDocker(t, `case "$*" in
  info) exit 0 ;;
  *" up "*) /bin/sleep 1 ;;
esac
exit 0
`)

	c := Detect()
	if err := c.Up(t.TempDir(), "gen.json", "localtrees-p"); err != nil {
		t.Fatalf("Up: %v", err)
	}
}

// A failed detection must be retried after the retry interval instead of being
// cached for the whole process lifetime.
func TestDetectionRetriesAfterFailure(t *testing.T) {
	shrink(t, &detectRetry, 50*time.Millisecond)
	t.Setenv("PATH", t.TempDir()) // no docker, no sudo

	c := Detect()
	if err := c.Available(); err == nil {
		t.Fatal("Available = nil with no docker on PATH, want a failure")
	}

	fakeDocker(t, "case \"$*\" in\n  info) exit 0 ;;\nesac\nexit 0\n")
	time.Sleep(detectRetry + 20*time.Millisecond)

	if err := c.Available(); err != nil {
		t.Fatalf("Available after retry = %v, want nil", err)
	}
}

// LOCALTREES_COMPOSE_UP_TIMEOUT overrides the compose up deadline. "0" means
// no deadline; an invalid value falls back to the default.
func TestComposeUpTimeout(t *testing.T) {
	cases := map[string]struct {
		env  string
		want time.Duration
	}{
		"default":  {"", 30 * time.Minute},
		"explicit": {"45m", 45 * time.Minute},
		"disabled": {"0", 0},
		"invalid":  {"bogus", 30 * time.Minute},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := composeUpTimeout(tc.env); got != tc.want {
				t.Fatalf("composeUpTimeout(%q) = %s, want %s", tc.env, got, tc.want)
			}
		})
	}
}

// With the override at "0", a slow compose up must outlive the default
// deadline instead of being killed.
func TestComposeUpZeroEnvDisablesDeadline(t *testing.T) {
	shrink(t, &upTimeout, 100*time.Millisecond)
	t.Setenv("LOCALTREES_COMPOSE_UP_TIMEOUT", "0")
	fakeDocker(t, `case "$*" in
  info) exit 0 ;;
  *" up "*) /bin/sleep 1 ;;
esac
exit 0
`)
	if err := Detect().Up(t.TempDir(), "gen.json", "localtrees-p"); err != nil {
		t.Fatalf("Up with the deadline disabled: %v", err)
	}
}

// compose config is a read of the file, not a live probe: it gets its own
// budget so shrinking probeTimeout does not make it fail.
func TestComposeConfigUsesOwnTimeout(t *testing.T) {
	shrink(t, &probeTimeout, 50*time.Millisecond)
	shrink(t, &configTimeout, 3*time.Second)
	fakeDocker(t, `case "$*" in
  info) exit 0 ;;
  *" config "*) /bin/sleep 0.3; printf '%s' '{"services":{"db":{"image":"x"}}}' ;;
esac
exit 0
`)
	if _, err := Detect().Config(t.TempDir(), "compose.yml"); err != nil {
		t.Fatalf("Config with its own budget: %v", err)
	}
}

// Detection must not share probeTimeout: a slow `docker info` is allowed its
// full detect budget while probes stay short.
func TestDetectionUsesOwnBudget(t *testing.T) {
	shrink(t, &probeTimeout, 50*time.Millisecond)
	shrink(t, &detectTimeout, 2*time.Second)
	fakeDocker(t, `case "$*" in
  info) /bin/sleep 0.3; exit 0 ;;
esac
exit 0
`)
	if err := Detect().Available(); err != nil {
		t.Fatalf("Available with its own budget: %v", err)
	}
}

// Within the retry window a failed detection is cached: no second `docker
// info`.
func TestDetectionNotRetriedWithinWindow(t *testing.T) {
	shrink(t, &detectRetry, 5*time.Second)
	logPath := fakeDocker(t, `case "$*" in
  info) exit 1 ;;
esac
exit 0
`)
	c := Detect()
	if err := c.Available(); err == nil {
		t.Fatal("Available = nil, want the cached failure")
	}
	if err := c.Available(); err == nil {
		t.Fatal("Available = nil on the cached retry, want the failure")
	}
	if got := countContaining(t, logPath, "info"); got != 1 {
		t.Fatalf("detection calls = %d, want 1 inside the retry window", got)
	}
}

// The `sudo -n docker` fallback exists for a Linux docker socket that denies
// the user. On macOS Docker Desktop there is no sudo path: probing it would
// only add a failure and a misleading hint.
func TestSudoFallbackOnlyRunsOnLinux(t *testing.T) {
	logPath := fakeDocker(t, `case "$*" in
  info) exit 1 ;;
esac
exit 0
`)
	dir := filepath.Dir(logPath)
	sudoLog := filepath.Join(dir, "sudo.log")
	sudo := "#!/bin/sh\necho \"$@\" >> \"$SUDO_LOG\"\nexit 0\n"
	if err := os.WriteFile(filepath.Join(dir, "sudo"), []byte(sudo), 0o755); err != nil {
		t.Fatalf("write fake sudo: %v", err)
	}
	t.Setenv("SUDO_LOG", sudoLog)

	old := goos
	t.Cleanup(func() { goos = old })

	goos = "linux"
	if err := Detect().Available(); err != nil {
		t.Fatalf("Available on linux = %v, want the sudo fallback to work", err)
	}
	if got := countContaining(t, sudoLog, "info"); got != 1 {
		t.Fatalf("sudo probe calls on linux = %d, want 1", got)
	}

	goos = "darwin"
	if err := Detect().Available(); err == nil {
		t.Fatal("Available on darwin = nil, want no sudo fallback")
	}
	if got := countContaining(t, sudoLog, "info"); got != 1 {
		t.Fatalf("sudo probe calls after darwin = %d, want still 1", got)
	}
}

func countContaining(t *testing.T, path, needle string) int {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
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
