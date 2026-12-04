package ports

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestAcquireIsStickyAcrossRelease(t *testing.T) {
	dir := t.TempDir()
	a := New(dir)

	p1, err := a.Acquire("meperpos//web", 0)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	if p1 < minPort || p1 > maxPort {
		t.Fatalf("port %d outside the reserved range", p1)
	}

	a.Release("meperpos//web")

	p2, err := a.Acquire("meperpos//web", 0)
	if err != nil {
		t.Fatalf("Acquire after release: %v", err)
	}
	if p2 != p1 {
		t.Fatalf("sticky port changed: %d -> %d", p1, p2)
	}
}

func TestDistinctKeysGetDistinctLivePorts(t *testing.T) {
	a := New(t.TempDir())

	seen := map[int]string{}
	for _, key := range []string{"a//web", "b//web", "c//web"} {
		p, err := a.Acquire(key, 0)
		if err != nil {
			t.Fatalf("Acquire %s: %v", key, err)
		}
		if prev, dup := seen[p]; dup {
			t.Fatalf("port %d handed to both %s and %s", p, prev, key)
		}
		seen[p] = key
	}
}

func TestLeasesSurviveReload(t *testing.T) {
	dir := t.TempDir()
	a := New(dir)
	p, err := a.Acquire("meperpos/fix-login/web", 0)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	a.Release("meperpos/fix-login/web")

	b := New(dir)
	got, ok := b.Lease("meperpos/fix-login/web")
	if !ok {
		t.Fatal("lease was not persisted")
	}
	if got != p {
		t.Fatalf("lease = %d, want %d", got, p)
	}
}

func TestAcquireHonoursPreferredPort(t *testing.T) {
	a := New(t.TempDir())

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	pref := ln.Addr().(*net.TCPAddr).Port
	ln.Close()

	got, err := a.Acquire("p//web", pref)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	if got != pref {
		t.Fatalf("got %d, want the declared port %d", got, pref)
	}

	// A second worktree declaring the same port must move, not steal it.
	other, err := a.Acquire("q//web", pref)
	if err != nil {
		t.Fatalf("second Acquire: %v", err)
	}
	if other == pref {
		t.Fatalf("port %d handed to two worktrees", pref)
	}
}

func TestLeasesFileIsPrivate(t *testing.T) {
	dir := t.TempDir()
	a := New(dir)
	if _, err := a.Acquire("meperpos//web", 0); err != nil {
		t.Fatalf("Acquire: %v", err)
	}

	fi, err := os.Stat(filepath.Join(dir, "leases.json"))
	if err != nil {
		t.Fatalf("stat leases.json: %v", err)
	}
	if got := fi.Mode().Perm(); got != 0o600 {
		t.Fatalf("leases.json mode = %04o, want 0600", got)
	}
}
