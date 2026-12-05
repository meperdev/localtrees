package ports

import (
	"net"
	"os"
	"path/filepath"
	"strings"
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

// Acquire must never hand out a port that is live in used, even when the random
// fallback happens to propose it. The generator is injected to make the
// collision deterministic instead of waiting for a 1-in-10000 draw.
func TestAcquireSkipsLivePortsOnRandomFallback(t *testing.T) {
	a := New(t.TempDir())

	live, err := a.Acquire("a//web", 0)
	if err != nil {
		t.Fatalf("first Acquire: %v", err)
	}

	candidate := 0
	for p := minPort; p <= maxPort; p++ {
		if p != live && portFree(p) {
			candidate = p
			break
		}
	}
	if candidate == 0 {
		t.Fatal("no free candidate port")
	}

	old := nextPort
	t.Cleanup(func() { nextPort = old })
	calls := 0
	nextPort = func() int {
		calls++
		if calls == 1 {
			return live // already live for a//web: must be skipped
		}
		return candidate
	}

	got, err := a.Acquire("b//web", 0)
	if err != nil {
		t.Fatalf("second Acquire: %v", err)
	}
	if got == live {
		t.Fatalf("Acquire returned port %d, already live for another key", live)
	}
	if got != candidate {
		t.Fatalf("Acquire = %d, want the first skipped-over candidate %d", got, candidate)
	}
	if calls != 2 {
		t.Fatalf("candidate generator calls = %d, want 2 (live port skipped)", calls)
	}
}

// The fallback is bounded: once every candidate is already live, Acquire fails
// with an English error instead of looping or double-leasing.
func TestAcquireFailsWhenEveryCandidateIsLive(t *testing.T) {
	a := New(t.TempDir())

	live, err := a.Acquire("a//web", 0)
	if err != nil {
		t.Fatalf("first Acquire: %v", err)
	}

	old := nextPort
	t.Cleanup(func() { nextPort = old })
	nextPort = func() int { return live }

	if _, err := a.Acquire("b//web", 0); err == nil {
		t.Fatal("expected an error when every candidate is already live")
	} else if !strings.Contains(err.Error(), "no free port") {
		t.Fatalf("error = %q, want a 'no free port' error", err)
	}
}
