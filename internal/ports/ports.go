// Package ports hands out ephemeral backend ports and remembers them, so a
// restarted worktree gets the same port back instead of a new one every time.
package ports

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"
)

const (
	minPort = 20000
	maxPort = 29999
)

// Allocator leases ports per key. Leases survive a daemon restart on disk;
// `used` tracks what is live right now.
type Allocator struct {
	mu     sync.Mutex
	path   string
	leases map[string]int
	used   map[int]string
}

// New loads leases from runtimeDir, ignoring a corrupt file: a lost lease costs
// a different port, not correctness.
func New(runtimeDir string) *Allocator {
	a := &Allocator{
		path:   filepath.Join(runtimeDir, "leases.json"),
		leases: map[string]int{},
		used:   map[int]string{},
	}
	if raw, err := os.ReadFile(a.path); err == nil {
		_ = json.Unmarshal(raw, &a.leases)
	}
	return a
}

// Acquire returns a port for key. When prefer is a declared port and it is
// free, it wins: a project that already wires 3004 into its frontend keeps
// 3004, and only the worktree that actually collides moves. Without prefer,
// the sticky port applies, then a free port in the reserved range.
func (a *Allocator) Acquire(key string, prefer int) (int, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if prefer > 0 && a.used[prefer] == "" && portFree(prefer) {
		a.leases[key] = prefer
		a.used[prefer] = key
		a.save()
		return prefer, nil
	}

	if p, ok := a.leases[key]; ok && a.used[p] == "" && portFree(p) {
		a.used[p] = key
		return p, nil
	}

	p, err := a.freePortInRange()
	if err != nil {
		return 0, err
	}
	a.leases[key] = p
	a.used[p] = key
	a.save()
	return p, nil
}

// Release frees the live lease but keeps the sticky port for the next Acquire
// of the same key.
func (a *Allocator) Release(key string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if p, ok := a.leases[key]; ok {
		delete(a.used, p)
	}
}

// Lease reports the sticky port for key, even when it is not live.
func (a *Allocator) Lease(key string) (int, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	p, ok := a.leases[key]
	return p, ok
}

// Adopt records a port as live for an adopted process. It skips the portFree
// check on purpose: the adopted process is already the one holding the port, so
// probing would either succeed and tell us nothing or race with the child.
func (a *Allocator) Adopt(key string, port int) {
	if port <= 0 {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.leases[key] = port
	a.used[port] = key
	a.save()
}

func (a *Allocator) save() {
	raw, err := json.MarshalIndent(a.leases, "", "  ")
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(a.path), 0o700)
	_ = os.Chmod(filepath.Dir(a.path), 0o700)
	_ = os.WriteFile(a.path, raw, 0o600)
	_ = os.Chmod(a.path, 0o600)
}

func portFree(p int) bool {
	ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(p)))
	if err != nil {
		return false
	}
	ln.Close()
	return true
}

// nextPort yields a random candidate in the reserved range. It is a variable so
// tests can inject a fixed sequence and prove the fallback skips live ports.
var nextPort = func() int {
	return minPort + rand.Intn(maxPort-minPort+1)
}

func (a *Allocator) freePortInRange() (int, error) {
	const attempts = 200
	for i := 0; i < attempts; i++ {
		p := nextPort()
		// A port live for another key is never free, even if nothing listens
		// on it yet: handing it out twice breaks routing for both keys.
		if _, taken := a.used[p]; taken {
			continue
		}
		if portFree(p) {
			return p, nil
		}
	}
	return 0, fmt.Errorf("no free port in %d-%d", minPort, maxPort)
}
