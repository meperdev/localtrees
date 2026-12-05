package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"localtrees/internal/client"
	"localtrees/internal/config"
)

// stubListener lets the port check exercise its happy path without binding a
// real port; the check must close it immediately.
type stubListener struct{ closed bool }

func (l *stubListener) Accept() (net.Conn, error) { return nil, errors.New("not implemented") }
func (l *stubListener) Close() error              { l.closed = true; return nil }
func (l *stubListener) Addr() net.Addr            { return stubAddr("127.0.0.1:0") }

type stubAddr string

func (a stubAddr) Network() string { return "tcp" }
func (a stubAddr) String() string  { return string(a) }

func chmodTemp(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(path, mode); err != nil {
		t.Fatalf("chmod %s: %v", path, err)
	}
}

// healthyDoctorEnv is a complete, injected environment where every check
// passes. Each test mutates one field to isolate its rule.
func healthyDoctorEnv(t *testing.T) doctorEnv {
	t.Helper()
	runtime := t.TempDir()
	chmodTemp(t, runtime, 0o700)
	service := filepath.Join(t.TempDir(), "localtrees.service")
	if err := os.WriteFile(service, []byte("unit"), 0o644); err != nil {
		t.Fatalf("write service file: %v", err)
	}
	return doctorEnv{
		goos:        "linux",
		configDir:   t.TempDir(),
		runtimeDir:  runtime,
		socketPath:  "/tmp/lt/localtreesd.sock",
		servicePath: service,
		port:        7080,
		portSource:  "default",
		info: func() (client.Info, error) {
			return client.Info{OK: true, Port: 7080, Bind: "127.0.0.1", PID: 4321, StartedAt: "2026-12-04T10:00:00Z"}, nil
		},
		listen: func(string, string) (net.Listener, error) { return &stubListener{}, nil },
		dial:   func(string, string, time.Duration) error { return nil },
		lookup: func(string) ([]string, error) { return []string{"127.0.0.1", "::1"}, nil },
		readFile: func(path string) ([]byte, error) {
			if strings.Contains(path, "/proc/version") {
				return []byte("Linux version 6.6.0"), nil
			}
			return nil, os.ErrNotExist
		},
		stat:  os.Stat,
		lstat: os.Lstat,
		load: func(string) (*config.Store, []error, error) {
			return &config.Store{Projects: map[string]config.Project{"meperpos": {ID: "meperpos"}}}, nil, nil
		},
		docker: func() bool { return true },
	}
}

func findCheck(t *testing.T, checks []doctorCheck, name string) doctorCheck {
	t.Helper()
	for _, c := range checks {
		if c.Check == name {
			return c
		}
	}
	t.Fatalf("check %q not found in %+v", name, checks)
	return doctorCheck{}
}

func TestRunDoctorHealthyEnvIsAllOK(t *testing.T) {
	checks := runDoctor(healthyDoctorEnv(t))
	if len(checks) != 8 {
		t.Fatalf("checks = %d, want 8", len(checks))
	}
	for _, c := range checks {
		if c.Status != doctorOK {
			t.Errorf("check %q = %s (%s), want ok", c.Check, c.Status, c.Detail)
		}
	}
	if doctorFailed(checks) {
		t.Fatal("healthy environment reported a failure")
	}
}

// A broken project file is a warning that names every problem, not a silent
// skip: the daemon would otherwise run with fewer routes than the user thinks.
func TestDoctorConfigListsProblems(t *testing.T) {
	env := healthyDoctorEnv(t)
	env.load = func(string) (*config.Store, []error, error) {
		return &config.Store{Projects: map[string]config.Project{"p": {ID: "p"}}},
			[]error{errors.New("p.json: invalid service id"), errors.New("q.json: invalid json")},
			nil
	}
	got := findCheck(t, runDoctor(env), "config")
	if got.Status != doctorWarn {
		t.Fatalf("status = %s, want warn", got.Status)
	}
	for _, want := range []string{"invalid service id", "invalid json"} {
		if !strings.Contains(got.Detail, want) {
			t.Errorf("detail does not mention %q: %s", want, got.Detail)
		}
	}
}

func TestDoctorConfigMissingDirFails(t *testing.T) {
	env := healthyDoctorEnv(t)
	env.configDir = filepath.Join(t.TempDir(), "missing")
	got := findCheck(t, runDoctor(env), "config")
	if got.Status != doctorFail {
		t.Fatalf("status = %s, want fail", got.Status)
	}
	if got.Next == "" {
		t.Error("missing config dir has no next step")
	}
}

// The runtime check reuses secureDir's rules read-only: a permissive directory
// is a failure and doctor must not chmod it.
func TestDoctorRuntimeRejectsPermissiveDir(t *testing.T) {
	env := healthyDoctorEnv(t)
	chmodTemp(t, env.runtimeDir, 0o755)
	got := findCheck(t, runDoctor(env), "runtime")
	if got.Status != doctorFail {
		t.Fatalf("status = %s, want fail", got.Status)
	}
	if !strings.Contains(got.Detail, "0700") {
		t.Errorf("detail does not name the required mode: %s", got.Detail)
	}
	fi, err := os.Stat(env.runtimeDir)
	if err != nil {
		t.Fatalf("stat runtime dir: %v", err)
	}
	if fi.Mode().Perm() != 0o755 {
		t.Fatalf("doctor changed the runtime dir mode to %o; it must stay read-only", fi.Mode().Perm())
	}
}

func TestDoctorRuntimeFailsOnLongSocketPath(t *testing.T) {
	env := healthyDoctorEnv(t)
	env.socketPath = "/tmp/" + strings.Repeat("x", socketPathLimit) + "/localtreesd.sock"
	got := findCheck(t, runDoctor(env), "runtime")
	if got.Status != doctorFail {
		t.Fatalf("status = %s, want fail", got.Status)
	}
	if !strings.Contains(got.Detail, "límite") {
		t.Errorf("detail does not mention the socket limit: %s", got.Detail)
	}
}

// A missing runtime dir is normal before the first run: doctor warns and does
// not create it.
func TestDoctorDoesNotCreateRuntimeDir(t *testing.T) {
	env := healthyDoctorEnv(t)
	env.runtimeDir = filepath.Join(t.TempDir(), "not-yet")
	got := findCheck(t, runDoctor(env), "runtime")
	if got.Status != doctorWarn {
		t.Fatalf("status = %s, want warn", got.Status)
	}
	if _, err := os.Stat(env.runtimeDir); !os.IsNotExist(err) {
		t.Fatalf("doctor created %s; it must stay read-only", env.runtimeDir)
	}
}

func TestDoctorDaemonDownWarnsWithUpNext(t *testing.T) {
	env := healthyDoctorEnv(t)
	env.info = func() (client.Info, error) { return client.Info{}, errors.New("connection refused") }
	checks := runDoctor(env)
	got := findCheck(t, checks, "daemon")
	if got.Status != doctorWarn {
		t.Fatalf("status = %s, want warn", got.Status)
	}
	if got.Next != "localtrees up" {
		t.Errorf("next = %q, want localtrees up", got.Next)
	}
	// The port check now owns the socket because no daemon runs.
	port := findCheck(t, checks, "port")
	if port.Status != doctorOK {
		t.Errorf("port = %s (%s), want ok when free", port.Status, port.Detail)
	}
}

// An adopted daemon from before the IPv6 listener gets a warning that names the
// restart instead of an opaque connection failure.
func TestDoctorDaemonMissingIPv6Warns(t *testing.T) {
	env := healthyDoctorEnv(t)
	env.dial = func(network, addr string, timeout time.Duration) error {
		return errors.New("connect: connection refused")
	}
	got := findCheck(t, runDoctor(env), "daemon")
	if got.Status != doctorWarn {
		t.Fatalf("status = %s, want warn", got.Status)
	}
	const want = "el daemon no escucha en ::1; reinicialo para que tome el listener IPv6"
	if !strings.Contains(got.Detail, want) {
		t.Errorf("detail = %q, want it to contain %q", got.Detail, want)
	}
}

func TestDoctorPortFreeIsOK(t *testing.T) {
	env := healthyDoctorEnv(t)
	env.info = func() (client.Info, error) { return client.Info{}, errors.New("down") }
	ln := &stubListener{}
	env.listen = func(network, addr string) (net.Listener, error) {
		if network != "tcp4" || addr != "127.0.0.1:7080" {
			t.Errorf("listen(%q, %q) = want tcp4 127.0.0.1:7080", network, addr)
		}
		return ln, nil
	}
	got := findCheck(t, runDoctor(env), "port")
	if got.Status != doctorOK {
		t.Fatalf("status = %s, want ok", got.Status)
	}
	if !strings.Contains(got.Detail, "7080") || !strings.Contains(got.Detail, "default") {
		t.Errorf("detail does not carry port and source: %s", got.Detail)
	}
	if !ln.closed {
		t.Error("doctor did not close the probe listener")
	}
}

func TestDoctorPortPermissionOnLinuxPrintsSysctl(t *testing.T) {
	env := healthyDoctorEnv(t)
	env.port = 80
	env.portSource = "settings"
	env.info = func() (client.Info, error) { return client.Info{}, errors.New("down") }
	env.listen = func(string, string) (net.Listener, error) {
		return nil, fmt.Errorf("listen tcp4 127.0.0.1:80: %w", os.ErrPermission)
	}
	env.readFile = func(path string) ([]byte, error) {
		if path == "/proc/sys/net/ipv4/ip_unprivileged_port_start" {
			return []byte("1024\n"), nil
		}
		return nil, os.ErrNotExist
	}
	got := findCheck(t, runDoctor(env), "port")
	if got.Status != doctorFail {
		t.Fatalf("status = %s, want fail", got.Status)
	}
	for _, want := range []string{
		"ip_unprivileged_port_start=1024",
		"sudo sysctl -w net.ipv4.ip_unprivileged_port_start=80",
	} {
		if !strings.Contains(got.Detail, want) {
			t.Errorf("detail does not contain %q: %s", want, got.Detail)
		}
	}
}

func TestDoctorPortInUseNamesThePort(t *testing.T) {
	env := healthyDoctorEnv(t)
	env.info = func() (client.Info, error) { return client.Info{}, errors.New("down") }
	env.listen = func(string, string) (net.Listener, error) {
		return nil, fmt.Errorf("listen tcp4: %w", syscall.EADDRINUSE)
	}
	got := findCheck(t, runDoctor(env), "port")
	if got.Status != doctorFail {
		t.Fatalf("status = %s, want fail", got.Status)
	}
	if !strings.Contains(got.Detail, "7080") || !strings.Contains(got.Detail, "uso") {
		t.Errorf("detail does not name the busy port: %s", got.Detail)
	}
}

func TestDoctorLocalhostHintUsesHostHeader(t *testing.T) {
	env := healthyDoctorEnv(t)
	env.lookup = func(string) ([]string, error) { return nil, errors.New("no such host") }
	got := findCheck(t, runDoctor(env), "localhost")
	if got.Status != doctorWarn {
		t.Fatalf("status = %s, want warn", got.Status)
	}
	want := "curl -H 'Host: doctor.localtrees.localhost' http://127.0.0.1:7080/"
	if !strings.Contains(got.Next, want) {
		t.Errorf("next = %q, want the Host-header workaround %q", got.Next, want)
	}
}

func TestDoctorPlatformDetectsWSL2(t *testing.T) {
	env := healthyDoctorEnv(t)
	env.readFile = func(path string) ([]byte, error) {
		if strings.Contains(path, "/proc/version") {
			return []byte("Linux version 5.15.90.1-microsoft-standard-WSL2"), nil
		}
		return nil, os.ErrNotExist
	}
	got := findCheck(t, runDoctor(env), "platform")
	if got.Status != doctorOK {
		t.Fatalf("status = %s, want ok", got.Status)
	}
	for _, want := range []string{"WSL2", "Windows"} {
		if !strings.Contains(got.Detail, want) {
			t.Errorf("detail does not mention %q: %s", want, got.Detail)
		}
	}
}

func TestDoctorPlatformRejectsNativeWindows(t *testing.T) {
	env := healthyDoctorEnv(t)
	env.goos = "windows"
	env.servicePath = ""
	got := findCheck(t, runDoctor(env), "platform")
	if got.Status != doctorFail {
		t.Fatalf("status = %s, want fail", got.Status)
	}
	if !strings.Contains(got.Next, "WSL2") {
		t.Errorf("next = %q, want a WSL2 pointer", got.Next)
	}
}

func TestDoctorDockerMissingIsWarnNotFail(t *testing.T) {
	env := healthyDoctorEnv(t)
	env.docker = func() bool { return false }
	checks := runDoctor(env)
	got := findCheck(t, checks, "docker")
	if got.Status != doctorWarn {
		t.Fatalf("status = %s, want warn", got.Status)
	}
	if doctorFailed(checks) {
		t.Fatal("a missing docker binary must not fail doctor")
	}
}

func TestDoctorServiceReportsFilePresence(t *testing.T) {
	env := healthyDoctorEnv(t)
	env.servicePath = filepath.Join(t.TempDir(), "missing.service")
	got := findCheck(t, runDoctor(env), "service")
	if got.Status != doctorWarn {
		t.Fatalf("status = %s, want warn", got.Status)
	}
	if !strings.Contains(got.Detail, "presencia") {
		t.Errorf("detail does not say it reports file presence: %s", got.Detail)
	}
	if got.Next != "localtrees service install" {
		t.Errorf("next = %q, want localtrees service install", got.Next)
	}
}

func TestDoctorMarks(t *testing.T) {
	for _, tt := range []struct{ status, want string }{
		{doctorOK, "✓"},
		{doctorWarn, "!"},
		{doctorFail, "✗"},
	} {
		if got := doctorMark(tt.status); got != tt.want {
			t.Errorf("doctorMark(%q) = %q, want %q", tt.status, got, tt.want)
		}
	}
}

func TestDoctorCheckJSONShape(t *testing.T) {
	raw, err := json.Marshal([]doctorCheck{{Check: "config", Status: doctorOK, Detail: "d", Next: "n"}})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	for _, key := range []string{`"check":"config"`, `"status":"ok"`, `"detail":"d"`, `"next":"n"`} {
		if !strings.Contains(string(raw), key) {
			t.Errorf("json %s does not contain %s", raw, key)
		}
	}
}

func TestDoctorFailedOnlyOnFail(t *testing.T) {
	if doctorFailed([]doctorCheck{{Status: doctorOK}, {Status: doctorWarn}}) {
		t.Fatal("ok and warn must not count as failure")
	}
	if !doctorFailed([]doctorCheck{{Status: doctorOK}, {Status: doctorFail}}) {
		t.Fatal("a fail must set the exit code")
	}
}

// Problems must be listed even when no project loaded: a malformed file with
// zero valid projects is exactly when the user needs the error text.
func TestDoctorConfigListsProblemsWithZeroProjects(t *testing.T) {
	env := healthyDoctorEnv(t)
	env.load = func(string) (*config.Store, []error, error) {
		return &config.Store{Projects: map[string]config.Project{}},
			[]error{errors.New("p.json: invalid json")}, nil
	}
	got := findCheck(t, runDoctor(env), "config")
	if got.Status != doctorWarn {
		t.Fatalf("status = %s, want warn", got.Status)
	}
	if !strings.Contains(got.Detail, "invalid json") {
		t.Errorf("detail does not list the problem: %s", got.Detail)
	}
}

func TestFileOwnerReportsCurrentUser(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("lstat: %v", err)
	}
	uid, ok := fileOwner(fi)
	if !ok {
		t.Skip("file ownership is unavailable on this platform")
	}
	if uid != userID() {
		t.Fatalf("fileOwner = %d, want userID() = %d", uid, userID())
	}
}
