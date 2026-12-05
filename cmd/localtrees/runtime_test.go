package main

import (
	"os"
	"path/filepath"
	"testing"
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

// serveArgs is the pure argv builder for a detached daemon. It must always
// carry the bind address, and flag a non-loopback one as unsafe so the daemon
// starts without dying on its own checkBind guard.
func TestServeArgsKeepBind(t *testing.T) {
	cases := []struct {
		name       string
		bind       string
		wantUnsafe bool
	}{
		{name: "loopback", bind: "127.0.0.1"},
		{name: "default", bind: "127.0.0.1"},
		{name: "all interfaces", bind: "0.0.0.0", wantUnsafe: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			args := serveArgs("/cfg", 7080, tc.bind)
			if len(args) == 0 || args[0] != "serve" {
				t.Fatalf("args = %v, want them to start with serve", args)
			}
			if !containsArg(args, "--bind", tc.bind) {
				t.Fatalf("args = %v, want --bind %s", args, tc.bind)
			}
			if containsArg(args, "--port", "7080") == false {
				t.Fatalf("args = %v, want --port 7080", args)
			}
			if got := containsArg(args, "--unsafe-bind", ""); got != tc.wantUnsafe {
				t.Fatalf("args = %v, unsafe = %v, want %v", args, got, tc.wantUnsafe)
			}
		})
	}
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
