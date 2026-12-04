package supervisor

import (
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"localtrees/internal/ports"
)

func newManager(t *testing.T) (*Manager, string) {
	t.Helper()
	dir := t.TempDir()
	return New(ports.New(dir), filepath.Join(dir, "logs")), dir
}

func TestUpIsIdempotentAndSubstitutesPort(t *testing.T) {
	m, _ := newManager(t)
	work := t.TempDir()
	out := filepath.Join(work, "port.txt")

	spec := Spec{
		Key:     "meperpos//web",
		Project: "meperpos",
		Service: "web",
		Cmd:     "echo \"$PORT\" > port.txt; sleep 30",
		Dir:     work,
	}

	first, err := m.Up(spec)
	if err != nil {
		t.Fatalf("Up: %v", err)
	}
	if first.Port == 0 {
		t.Fatal("no port assigned")
	}

	second, err := m.Up(spec)
	if err != nil {
		t.Fatalf("second Up: %v", err)
	}
	if second.PID != first.PID {
		t.Fatalf("second Up started a new process: %d -> %d", first.PID, second.PID)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		raw, err := os.ReadFile(out)
		if err == nil && strings.TrimSpace(string(raw)) != "" {
			got := strings.TrimSpace(string(raw))
			if got != strconv.Itoa(first.Port) {
				t.Fatalf("child saw PORT=%s, want %d", got, first.Port)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the child never wrote its PORT")
}

func TestDownKillsTheProcessGroup(t *testing.T) {
	m, _ := newManager(t)
	work := t.TempDir()

	spec := Spec{
		Key:     "p//api",
		Project: "p",
		Service: "api",
		Cmd:     "sleep 60",
		Dir:     work,
	}

	st, err := m.Up(spec)
	if err != nil {
		t.Fatalf("Up: %v", err)
	}
	if st.PID == 0 {
		t.Fatal("no PID")
	}

	if err := m.Down("p//api"); err != nil {
		t.Fatalf("Down: %v", err)
	}

	if err := syscall.Kill(st.PID, 0); err == nil {
		t.Fatalf("process %d survived Down", st.PID)
	}

	statuses := m.List()
	if len(statuses) != 1 || statuses[0].State != "exited" {
		t.Fatalf("states = %+v, want one exited", statuses)
	}
}

func TestDownAllMatchesOnlyItsPrefix(t *testing.T) {
	m, _ := newManager(t)
	work := t.TempDir()

	if _, err := m.Up(Spec{Key: "p//a", Project: "p", Service: "a", Cmd: "sleep 60", Dir: work}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Up(Spec{Key: "p/fix//a", Project: "p", Worktree: "fix", Service: "a", Cmd: "sleep 60", Dir: work}); err != nil {
		t.Fatal(err)
	}

	if err := m.DownAll("p//"); err != nil {
		t.Fatal(err)
	}

	for _, st := range m.List() {
		switch st.Key {
		case "p//a":
			if st.State != "exited" {
				t.Errorf("%s = %s, want exited", st.Key, st.State)
			}
		case "p/fix//a":
			if st.State == "exited" {
				t.Errorf("%s was killed by a foreign prefix", st.Key)
			}
		}
	}
}

func TestUpFailsOnMissingWorkdir(t *testing.T) {
	m, _ := newManager(t)
	_, err := m.Up(Spec{Key: "p//x", Cmd: "true", Dir: filepath.Join(t.TempDir(), "nope")})
	if err == nil {
		t.Fatal("expected an error for a missing working directory")
	}
}

func TestDeclaredPortWinsWhenFree(t *testing.T) {
	m, _ := newManager(t)
	work := t.TempDir()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	pref := ln.Addr().(*net.TCPAddr).Port
	ln.Close()

	st, err := m.Up(Spec{Key: "p//web", Service: "web", Cmd: "sleep 20", Dir: work, Port: pref})
	if err != nil {
		t.Fatalf("Up: %v", err)
	}
	if st.Port != pref {
		t.Fatalf("port = %d, want the declared %d", st.Port, pref)
	}
}
