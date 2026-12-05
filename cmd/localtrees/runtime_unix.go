//go:build unix

package main

import (
	"fmt"
	"net"
	"os"
	"syscall"
)

// platformSupported reports whether serve runs natively here. Unix has the
// process groups and unix sockets localtrees needs.
func platformSupported() bool { return true }

// userID is the current uid: the runtime dir name and launchctl domain need it.
func userID() int { return os.Getuid() }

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

// fileOwner returns the uid that owns fi. It backs doctor's read-only runtime
// check, which must not chmod anything.
func fileOwner(fi os.FileInfo) (int, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return int(st.Uid), true
}
