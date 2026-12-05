package main

import (
	"fmt"
	"net"
	"os"
	"strconv"
	"syscall"

	"localtrees/internal/client"
)

// serveArgs builds the argv for a detached daemon. It always carries the bind
// address and never re-adds --unsafe-bind: only the caller's explicit choice
// can expose the control API, so a restart can never do it by accident.
func serveArgs(configDir string, port int, bind string) []string {
	if bind == "" {
		bind = "127.0.0.1"
	}
	return []string{
		"serve",
		"--config", configDir,
		"--port", strconv.Itoa(port),
		"--bind", bind,
	}
}

// isLoopbackBind reports whether bind stays on this machine.
func isLoopbackBind(bind string) bool {
	if bind == "localhost" {
		return true
	}
	if ip := net.ParseIP(bind); ip != nil && ip.IsLoopback() {
		return true
	}
	return false
}

// checkBind refuses a non-loopback listen address unless the user explicitly
// accepts the exposure with --unsafe-bind. The dashboard is protected, but the
// proxy itself speaks plain HTTP for every project, so binding a LAN address is
// a deliberate choice, not a default.
func checkBind(bind string, unsafe bool) error {
	if unsafe {
		return nil
	}
	if isLoopbackBind(bind) {
		return nil
	}
	return fmt.Errorf("binding to %s would expose the control API and every project beyond this machine; pass --unsafe-bind to accept that", bind)
}

// restartBind decides where to bring the daemon back after a restart. The
// previous address is preserved only when it is loopback; a daemon that had
// been exposed on a LAN address comes back safely on 127.0.0.1 with a warning,
// and the user can opt back in explicitly.
func restartBind(previous string) (bind, warning string) {
	if previous == "" || isLoopbackBind(previous) {
		if previous == "" {
			return "127.0.0.1", ""
		}
		return previous, ""
	}
	return "127.0.0.1", fmt.Sprintf(
		"el daemon anterior escuchaba en %s; para volver a exponerlo: localtrees serve --bind %s --unsafe-bind",
		previous, previous)
}

type daemonAction int

const (
	// actionStart boots a daemon because none answers.
	actionStart daemonAction = iota
	// actionReuse keeps the running daemon; common.port may be adopted from it.
	actionReuse
	// actionRestart replaces the running daemon because it disagrees with an
	// explicit request (another config dir or another requested port).
	actionRestart
)

// decideDaemon is the pure policy behind ensureDaemon. A running daemon with
// the same config is reused even when the resolved port is the default: a
// client that asked for nothing adopts whatever port the daemon already owns.
// Only an explicit port or a different config forces a restart.
func decideDaemon(running bool, info client.Info, cfg string, port int, explicit bool) daemonAction {
	if !running {
		return actionStart
	}
	if info.Config != cfg {
		return actionRestart
	}
	if info.Port == port {
		return actionReuse
	}
	if !explicit {
		return actionReuse
	}
	return actionRestart
}

// listenProxy binds the proxy. For the default bind it listens on both loopback
// stacks: WHATWG Fetch resolves localhost to ::1 first, so an IPv4-only listener
// makes curl and Node see "connection refused" for *.localhost. An explicit
// bind keeps a single listener, and a host without IPv6 falls back to IPv4 with
// a warning instead of failing.
func listenProxy(bind string, port int, defaultBind bool) ([]net.Listener, error) {
	addr := net.JoinHostPort(bind, strconv.Itoa(port))
	if !defaultBind || (bind != "127.0.0.1" && bind != "localhost") {
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			return nil, err
		}
		return []net.Listener{ln}, nil
	}

	v4, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return nil, err
	}
	v6, err := net.Listen("tcp6", net.JoinHostPort("::1", strconv.Itoa(port)))
	if err != nil {
		fmt.Fprintf(os.Stderr, "localtrees: no pude escuchar en [::1]:%d (%v); sigo solo en 127.0.0.1:%d\n", port, err, port)
		return []net.Listener{v4}, nil
	}
	return []net.Listener{v4, v6}, nil
}

func closeListeners(lns []net.Listener) {
	for _, ln := range lns {
		_ = ln.Close()
	}
}

// secureDir creates the runtime directory with mode 0700, or validates an
// existing one: it must be a directory owned by this uid, not a symlink, and
// world-accessible bits are removed.
func secureDir(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		if !os.IsNotExist(err) {
			return err
		}
		if err := os.MkdirAll(path, 0o700); err != nil {
			return err
		}
		// MkdirAll honours the umask; force the mode the caller asked for.
		return os.Chmod(path, 0o700)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("runtime dir %s is a symlink; refusing to use it", path)
	}
	if !fi.IsDir() {
		return fmt.Errorf("runtime dir %s is not a directory", path)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
		return fmt.Errorf("runtime dir %s is owned by uid %d, not %d", path, st.Uid, os.Getuid())
	}
	if fi.Mode().Perm()&0o077 != 0 {
		if err := os.Chmod(path, 0o700); err != nil {
			return err
		}
	}
	return nil
}

// listenUnix creates the unix socket with a restrictive umask, so the file is
// never observable with a permissive mode between listen and chmod. The
// explicit chmod is a second guard for platforms where umask does not apply.
func listenUnix(path string) (net.Listener, error) {
	old := syscall.Umask(0o177)
	defer syscall.Umask(old)

	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}
