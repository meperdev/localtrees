package main

import (
	"context"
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
)

func TestCheckBind(t *testing.T) {
	cases := []struct {
		name    string
		bind    string
		unsafe  bool
		wantErr bool
	}{
		{name: "ipv4 loopback", bind: "127.0.0.1"},
		{name: "ipv6 loopback", bind: "::1"},
		{name: "localhost name", bind: "localhost"},
		{name: "all interfaces", bind: "0.0.0.0", wantErr: true},
		{name: "lan address", bind: "192.168.1.10", wantErr: true},
		{name: "all interfaces unsafe", bind: "0.0.0.0", unsafe: true},
		{name: "lan address unsafe", bind: "192.168.1.10", unsafe: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := checkBind(tc.bind, tc.unsafe)
			if tc.wantErr && err == nil {
				t.Fatalf("checkBind(%q, %v) = nil, want an error", tc.bind, tc.unsafe)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("checkBind(%q, %v) = %v, want nil", tc.bind, tc.unsafe, err)
			}
		})
	}
}

func TestSecureDirCreates0700(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "localtrees")
	if err := secureDir(path); err != nil {
		t.Fatalf("secureDir: %v", err)
	}
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("lstat: %v", err)
	}
	if !fi.IsDir() {
		t.Fatal("secureDir did not create a directory")
	}
	if got := fi.Mode().Perm(); got != 0o700 {
		t.Fatalf("mode = %04o, want 0700", got)
	}
}

func TestSecureDirTightensOwnDir(t *testing.T) {
	path := filepath.Join(t.TempDir(), "runtime")
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := secureDir(path); err != nil {
		t.Fatalf("secureDir: %v", err)
	}
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("lstat: %v", err)
	}
	if got := fi.Mode().Perm(); got != 0o700 {
		t.Fatalf("mode = %04o, want 0700", got)
	}
}

func TestSecureDirRejectsSymlink(t *testing.T) {
	link := filepath.Join(t.TempDir(), "runtime-link")
	if err := os.Symlink(t.TempDir(), link); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	if err := secureDir(link); err == nil {
		t.Fatal("secureDir accepted a symlink")
	}
}

func TestListenUnixSocketIs0600(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "localtreesd.sock")
	ln, err := listenUnix(sock)
	if err != nil {
		t.Fatalf("listenUnix: %v", err)
	}
	defer ln.Close()

	fi, err := os.Lstat(sock)
	if err != nil {
		t.Fatalf("lstat: %v", err)
	}
	if got := fi.Mode().Perm(); got != 0o600 {
		t.Fatalf("socket mode = %04o, want 0600", got)
	}
}

// The unix socket path must fit in sun_path before Listen is called. macOS
// allows 104 bytes including the trailing NUL, the tightest of the supported
// systems, so 103 usable bytes is the limit. A too-long path is a named error
// with a fix, not an opaque listen failure.
func TestCheckSocketPath(t *testing.T) {
	limit := strings.Repeat("a", socketPathLimit)
	if err := checkSocketPath(limit); err != nil {
		t.Fatalf("checkSocketPath(%d bytes) = %v, want nil", len(limit), err)
	}

	tooLong := strings.Repeat("a", socketPathLimit+1)
	err := checkSocketPath(tooLong)
	if err == nil {
		t.Fatalf("checkSocketPath(%d bytes) = nil, want an error", len(tooLong))
	}
	for _, want := range []string{tooLong, "TMPDIR", "XDG_RUNTIME_DIR"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error = %q, missing %q", err, want)
		}
	}
}

// serveArgs is the pure argv builder for a detached daemon. It carries the
// bind it is given and never re-adds --unsafe-bind behind the user's back: a
// restart that inherits a non-loopback bind would silently re-expose the
// control API.
func TestServeArgsNeverAutoAddsUnsafeBind(t *testing.T) {
	for _, bind := range []string{"127.0.0.1", "localhost", "::1", "0.0.0.0"} {
		t.Run(bind, func(t *testing.T) {
			args := serveArgs("/cfg", 7080, bind)
			if len(args) == 0 || args[0] != "serve" {
				t.Fatalf("args = %v, want them to start with serve", args)
			}
			if !containsArg(args, "--bind", bind) {
				t.Fatalf("args = %v, want --bind %s", args, bind)
			}
			if !containsArg(args, "--port", "7080") {
				t.Fatalf("args = %v, want --port 7080", args)
			}
			if containsArg(args, "--unsafe-bind", "") {
				t.Fatalf("args = %v, must never carry --unsafe-bind", args)
			}
		})
	}
}

func TestDecideDaemon(t *testing.T) {
	runningOn80 := client.Info{OK: true, Config: "/cfg", Port: 80, Bind: "127.0.0.1"}
	cases := []struct {
		name     string
		running  bool
		info     client.Info
		cfg      string
		port     int
		explicit bool
		want     daemonAction
	}{
		{
			name:    "same config and no explicit port adopts the running 80",
			running: true, info: runningOn80, cfg: "/cfg", port: 7080, want: actionReuse,
		},
		{
			name:    "same config and same port reuses",
			running: true, info: runningOn80, cfg: "/cfg", port: 80, explicit: true, want: actionReuse,
		},
		{
			name:    "explicit different port restarts",
			running: true, info: runningOn80, cfg: "/cfg", port: 7080, explicit: true, want: actionRestart,
		},
		{
			name:    "different config restarts",
			running: true, info: client.Info{OK: true, Config: "/other", Port: 7080}, cfg: "/cfg", port: 7080, want: actionRestart,
		},
		{
			name:    "nothing running starts",
			running: false, cfg: "/cfg", port: 7080, want: actionStart,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := decideDaemon(tc.running, tc.info, tc.cfg, tc.port, tc.explicit); got != tc.want {
				t.Fatalf("decideDaemon = %v, want %v", got, tc.want)
			}
		})
	}
}

// A restart preserves the previous bind only when it is loopback. A daemon
// that had been exposed on a LAN address comes back on 127.0.0.1 with a hint,
// never on the exposed address by accident.
func TestRestartBindKeepsOnlyLoopback(t *testing.T) {
	cases := []struct {
		name       string
		previous   string
		wantBind   string
		wantWarned bool
	}{
		{name: "ipv4 loopback", previous: "127.0.0.1", wantBind: "127.0.0.1"},
		{name: "localhost", previous: "localhost", wantBind: "localhost"},
		{name: "ipv6 loopback", previous: "::1", wantBind: "::1"},
		{name: "empty falls back to loopback", previous: "", wantBind: "127.0.0.1"},
		{name: "wildcard resets to loopback", previous: "0.0.0.0", wantBind: "127.0.0.1", wantWarned: true},
		{name: "lan resets to loopback", previous: "192.168.1.10", wantBind: "127.0.0.1", wantWarned: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bind, warning := restartBind(tc.previous)
			if bind != tc.wantBind {
				t.Fatalf("restartBind(%q) bind = %q, want %q", tc.previous, bind, tc.wantBind)
			}
			if tc.wantWarned {
				if warning == "" || !strings.Contains(warning, tc.previous) || !strings.Contains(warning, "--unsafe-bind") {
					t.Fatalf("warning = %q, want %q and --unsafe-bind", warning, tc.previous)
				}
			} else if warning != "" {
				t.Fatalf("warning = %q, want none", warning)
			}
		})
	}
}

// Port 0 lets the kernel pick a free port under the listener instead of
// releasing a probe port first, which is the TOCTOU window the old tests had.
func TestListenProxySingleListenerForExplicitBind(t *testing.T) {
	lns, err := listenProxy("127.0.0.1", 0, false)
	if err != nil {
		t.Fatalf("listenProxy: %v", err)
	}
	defer closeListeners(lns)
	if len(lns) != 1 {
		t.Fatalf("listeners = %d, want 1 for an explicit bind", len(lns))
	}
	if port := lns[0].Addr().(*net.TCPAddr).Port; port == 0 {
		t.Fatal("explicit bind did not get an assigned port")
	}
}

func TestListenProxyDualStackForDefaultBind(t *testing.T) {
	if !ipv6LoopbackAvailable() {
		t.Skip("::1 is not available on this host")
	}
	lns, err := listenProxy("127.0.0.1", 0, true)
	if err != nil {
		t.Fatalf("listenProxy: %v", err)
	}
	defer closeListeners(lns)
	if len(lns) != 2 {
		t.Fatalf("listeners = %d, want 2 for the default bind", len(lns))
	}
	v4 := lns[0].Addr().(*net.TCPAddr).Port
	v6 := lns[1].Addr().(*net.TCPAddr).Port
	if v4 == 0 || v4 != v6 {
		t.Fatalf("dual-stack ports = (%d, %d), want one assigned port shared by both", v4, v6)
	}
}

func ipv6LoopbackAvailable() bool {
	ln, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		return false
	}
	_ = ln.Close()
	return true
}

// containsArg reports whether args has flag followed by value. An empty value
// matches the flag alone, which is how boolean flags are written.
func containsArg(args []string, flag, value string) bool {
	for i, a := range args {
		if a != flag {
			continue
		}
		if value == "" || i+1 < len(args) && args[i+1] == value {
			return true
		}
	}
	return false
}

// claimSocket must never unlink a socket whose daemon still answers: that is
// how the live daemon lost its control socket.
func TestClaimSocketRefusesLiveDaemon(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "localtreesd.sock")
	if err := os.WriteFile(sock, []byte("live"), 0o600); err != nil {
		t.Fatalf("seed socket file: %v", err)
	}
	probed := ""
	probe := func(path string) (client.Info, error) {
		probed = path
		return client.Info{OK: true, PID: 4242}, nil
	}

	err := claimSocket(sock, probe)
	want := "ya hay un daemon escuchando en " + sock + " (pid 4242); usá ese o bajalo antes"
	if err == nil || err.Error() != want {
		t.Fatalf("claimSocket = %v, want %q", err, want)
	}
	if probed != sock {
		t.Fatalf("probe called with %q, want %q", probed, sock)
	}
	if _, statErr := os.Stat(sock); statErr != nil {
		t.Fatalf("claimSocket removed the live socket: %v", statErr)
	}
}

// A socket file nobody answers on is stale: remove it so serve can bind. Only
// a refused connection or a vanished path means stale; a timeout or a decode
// error means something is still listening.
func TestClaimSocketRemovesStaleFile(t *testing.T) {
	cases := []struct {
		name string
		err  error
	}{
		{"econnrefused", fmt.Errorf("dial unix: %w", syscall.ECONNREFUSED)},
		{"enoent", fmt.Errorf("dial unix: %w", syscall.ENOENT)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sock := filepath.Join(t.TempDir(), "localtreesd.sock")
			if err := os.WriteFile(sock, []byte("stale"), 0o600); err != nil {
				t.Fatalf("seed stale socket file: %v", err)
			}
			probe := func(string) (client.Info, error) {
				return client.Info{}, tc.err
			}

			if err := claimSocket(sock, probe); err != nil {
				t.Fatalf("claimSocket(stale) = %v, want nil", err)
			}
			if _, err := os.Stat(sock); !os.IsNotExist(err) {
				t.Fatalf("stale socket still present (stat err = %v)", err)
			}
		})
	}
}

// A probe that times out or returns an answer that does not decode is not a
// dead socket: something holds it, so serve must not unlink it.
func TestClaimSocketRefusesUncertainProbe(t *testing.T) {
	cases := []struct {
		name string
		err  error
	}{
		{"timeout", context.DeadlineExceeded},
		{"decode error", errors.New("invalid character 'x' looking for beginning of value")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sock := filepath.Join(t.TempDir(), "localtreesd.sock")
			if err := os.WriteFile(sock, []byte("held"), 0o600); err != nil {
				t.Fatalf("seed socket file: %v", err)
			}
			probe := func(string) (client.Info, error) {
				return client.Info{}, tc.err
			}

			if err := claimSocket(sock, probe); err == nil {
				t.Fatal("claimSocket removed a socket that still answers")
			}
			if _, err := os.Stat(sock); err != nil {
				t.Fatalf("claimSocket removed the held socket: %v", err)
			}
		})
	}
}

// A missing socket needs no probe and no removal.
func TestClaimSocketMissingFile(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "localtreesd.sock")
	called := false
	probe := func(string) (client.Info, error) {
		called = true
		return client.Info{}, nil
	}

	if err := claimSocket(sock, probe); err != nil {
		t.Fatalf("claimSocket(missing) = %v, want nil", err)
	}
	if called {
		t.Fatal("claimSocket probed a socket that does not exist")
	}
}

// adoptRunningPort is the :80 migration: a client that asked for no port takes
// the one the running daemon owns and persists it exactly once, unless a
// setting already exists or the port was explicit.
func TestAdoptRunningPort(t *testing.T) {
	running := client.Info{OK: true, Port: 80}

	t.Run("no setting adopts and persists once", func(t *testing.T) {
		c := &common{port: 7080}
		reads, writes := 0, 0
		written := 0
		read := func() (int, bool) { reads++; return 0, false }
		write := func(port int) error { writes++; written = port; return nil }

		adoptRunningPort(running, c, read, write)
		if c.port != 80 {
			t.Fatalf("port = %d, want the daemon's 80", c.port)
		}
		if reads != 1 || writes != 1 || written != 80 {
			t.Fatalf("reads = %d, writes = %d, written = %d; want one read and one write of 80", reads, writes, written)
		}
	})

	t.Run("existing setting is not overwritten", func(t *testing.T) {
		c := &common{port: 7080}
		writes := 0
		read := func() (int, bool) { return 8080, true }
		write := func(int) error { writes++; return nil }

		adoptRunningPort(running, c, read, write)
		if c.port != 80 {
			t.Fatalf("port = %d, want the adopted 80", c.port)
		}
		if writes != 0 {
			t.Fatalf("writes = %d, want none: the setting already exists", writes)
		}
	})

	t.Run("explicit port is never adopted", func(t *testing.T) {
		c := &common{port: 9000, portExplicit: true}
		reads, writes := 0, 0
		read := func() (int, bool) { reads++; return 0, false }
		write := func(int) error { writes++; return nil }

		adoptRunningPort(running, c, read, write)
		if c.port != 9000 || reads != 0 || writes != 0 {
			t.Fatalf("explicit port changed: port=%d reads=%d writes=%d", c.port, reads, writes)
		}
	})
}

// runtimeDirProblem is the one read-only policy secureDir and doctor share.
// A permissive mode is fixable; a symlink is not.
func TestRuntimeDirProblem(t *testing.T) {
	t.Run("permissive dir is fixable", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Chmod(dir, 0o755); err != nil {
			t.Fatalf("chmod: %v", err)
		}
		problem, fixable := runtimeDirProblem(dir, os.Lstat)
		if problem == "" || !fixable {
			t.Fatalf("runtimeDirProblem = (%q, %v), want a fixable problem", problem, fixable)
		}
		if !strings.Contains(problem, "0700") {
			t.Errorf("problem does not name the required mode: %s", problem)
		}
		fi, err := os.Stat(dir)
		if err != nil {
			t.Fatalf("stat: %v", err)
		}
		if fi.Mode().Perm() != 0o755 {
			t.Fatalf("runtimeDirProblem changed the dir to %o", fi.Mode().Perm())
		}
	})

	t.Run("symlink is not fixable", func(t *testing.T) {
		link := filepath.Join(t.TempDir(), "runtime-link")
		if err := os.Symlink(t.TempDir(), link); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		problem, fixable := runtimeDirProblem(link, os.Lstat)
		if problem == "" || fixable {
			t.Fatalf("runtimeDirProblem(symlink) = (%q, %v), want a non-fixable problem", problem, fixable)
		}
	})

	t.Run("missing dir is not a problem", func(t *testing.T) {
		problem, fixable := runtimeDirProblem(filepath.Join(t.TempDir(), "not-yet"), os.Lstat)
		if problem != "" || fixable {
			t.Fatalf("runtimeDirProblem(missing) = (%q, %v), want none", problem, fixable)
		}
	})
}

// The production probe must give up within its 500 ms budget on a socket that
// accepts connections but never answers, so serve cannot hang on a stale one.
func TestProbeDaemonTimesOutOnSilentSocket(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "silent.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	start := time.Now()
	if _, err := probeDaemon(sock); err == nil {
		t.Fatal("probeDaemon accepted a socket that never answered")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("probeDaemon took %v, want it bounded near 500 ms", elapsed)
	}
}
