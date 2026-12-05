package main

import (
	"fmt"
	"net"
	"os"
	"strconv"
	"syscall"
)

// serveArgs builds the argv for a detached daemon. It always carries the bind
// address, and marks a non-loopback one unsafe so the daemon does not die on
// its own checkBind guard.
func serveArgs(configDir string, port int, bind string) []string {
	if bind == "" {
		bind = "127.0.0.1"
	}
	args := []string{
		"serve",
		"--config", configDir,
		"--port", strconv.Itoa(port),
		"--bind", bind,
	}
	if checkBind(bind, false) != nil {
		args = append(args, "--unsafe-bind")
	}
	return args
}

// checkBind refuses a non-loopback listen address unless the user explicitly
// accepts the exposure with --unsafe-bind. The dashboard is protected, but the
// proxy itself speaks plain HTTP for every project, so binding a LAN address is
// a deliberate choice, not a default.
func checkBind(bind string, unsafe bool) error {
	if unsafe {
		return nil
	}
	if bind == "localhost" {
		return nil
	}
	if ip := net.ParseIP(bind); ip != nil && ip.IsLoopback() {
		return nil
	}
	return fmt.Errorf("binding to %s would expose the control API and every project beyond this machine; pass --unsafe-bind to accept that", bind)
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
