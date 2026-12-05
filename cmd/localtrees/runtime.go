package main

import (
	"fmt"
	"net"
	"os"
	"strconv"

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

// socketPathLimit is the shortest sun_path limit across the supported unixes:
// macOS allows 104 bytes including the terminating NUL, so 103 usable bytes.
// Linux allows 108; validating against the tightest one keeps a macOS-only
// failure from reaching users as an opaque listen error.
const socketPathLimit = 103

// checkSocketPath rejects a socket path that cannot fit in sun_path before
// Listen is called. The user can usually fix it by pointing TMPDIR or
// XDG_RUNTIME_DIR at a shorter directory.
func checkSocketPath(path string) error {
	if len(path) <= socketPathLimit {
		return nil
	}
	return fmt.Errorf(
		"la ruta del socket %s mide %d bytes y el límite es %d; usá un TMPDIR o XDG_RUNTIME_DIR más corto (por ejemplo /tmp/lt)",
		path, len(path), socketPathLimit)
}

// checkPlatform refuses to run serve natively where localtrees has no process
// groups or unix sockets.
func checkPlatform() error {
	if platformSupported() {
		return nil
	}
	return fmt.Errorf("localtrees no corre nativo en este sistema; usalo dentro de WSL2 (ver README)")
}
