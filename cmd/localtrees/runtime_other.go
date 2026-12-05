//go:build !unix

package main

import (
	"errors"
	"net"
	"os"
)

// platformSupported reports that serve is not supported natively outside unix:
// Windows users run localtrees inside WSL2.
func platformSupported() bool { return false }

// userID has no meaning outside unix. serve refuses to run before the runtime
// dir is used, so the zero value never leaks into a path that matters.
func userID() int { return 0 }

// secureDir keeps the shared code compiling. serve exits with the WSL2 hint
// before it gets here, but the policy is the same as unix.
func secureDir(path string) error {
	if _, err := os.Lstat(path); err != nil {
		if !os.IsNotExist(err) {
			return err
		}
		if err := os.MkdirAll(path, 0o700); err != nil {
			return err
		}
		return os.Chmod(path, 0o700)
	}
	problem, fixable := runtimeDirProblem(path, os.Lstat)
	if problem == "" {
		return nil
	}
	if !fixable {
		return errors.New(problem)
	}
	return os.Chmod(path, 0o700)
}

// listenUnix is unreachable: checkPlatform stops serve first.
func listenUnix(path string) (net.Listener, error) {
	return nil, errors.New("unix sockets are not supported on this platform")
}

// fileOwner has no portable ownership source outside unix; doctor skips the
// owner check there.
func fileOwner(fi os.FileInfo) (int, bool) {
	return 0, false
}
