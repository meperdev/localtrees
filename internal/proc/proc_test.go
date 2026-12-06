//go:build unix

package proc

import (
	"os"
	"os/exec"
	"strconv"
	"testing"
	"time"
)

func TestNewGroupAttr(t *testing.T) {
	attr := NewGroupAttr()
	if attr == nil {
		t.Fatal("NewGroupAttr returned nil")
	}
	if !attr.Setpgid {
		t.Fatalf("NewGroupAttr = %+v, want Setpgid set", attr)
	}
}

func TestDetachedAttr(t *testing.T) {
	attr := DetachedAttr()
	if attr == nil {
		t.Fatal("DetachedAttr returned nil")
	}
	if !attr.Setsid {
		t.Fatalf("DetachedAttr = %+v, want Setsid set", attr)
	}
}

func TestStartTimeIdentifiesCurrentProcess(t *testing.T) {
	token, ok := StartTime(os.Getpid())
	if !ok {
		// StartTime only has a portable source on Linux; on macOS and other
		// unixes adoption is disabled because a record is never trusted
		// without a start-time token.
		t.Skip("StartTime is unavailable on this platform")
	}
	if token == "" {
		t.Fatal("StartTime(self) returned an empty token")
	}
	if _, err := strconv.ParseUint(token, 10, 64); err != nil {
		t.Fatalf("StartTime token %q is not numeric: %v", token, err)
	}
	if _, ok := StartTime(0); ok {
		t.Fatal("StartTime(0) = ok, want false")
	}
}

// A group signal must reach the whole group, including a child that ignores
// TERM, and the group must report dead afterwards.
func TestSignalGroupReachesTheWholeGroup(t *testing.T) {
	cmd := exec.Command("/bin/sh", "-c", "trap '' TERM; sleep 30")
	cmd.SysProcAttr = NewGroupAttr()
	if err := cmd.Start(); err != nil {
		t.Fatalf("start child group: %v", err)
	}
	pgid := cmd.Process.Pid
	t.Cleanup(func() { _ = SignalGroup(pgid, Kill) })

	waitForGroup(t, pgid, true)
	if err := SignalGroup(pgid, Term); err != nil {
		t.Fatalf("SignalGroup(Term): %v", err)
	}
	// The shell ignores TERM, so the group is still alive until Kill.
	if !GroupAlive(pgid) {
		t.Fatal("group died on TERM despite tracing TERM as ignored")
	}
	if err := SignalGroup(pgid, Kill); err != nil {
		t.Fatalf("SignalGroup(Kill): %v", err)
	}
	_ = cmd.Wait()
	waitForGroup(t, pgid, false)
}

func TestSignalProcessStopsOneProcess(t *testing.T) {
	cmd := exec.Command("/bin/sh", "-c", "exec sleep 30")
	cmd.SysProcAttr = NewGroupAttr()
	if err := cmd.Start(); err != nil {
		t.Fatalf("start child: %v", err)
	}
	pid := cmd.Process.Pid
	t.Cleanup(func() { _ = SignalProcess(pid, Kill) })

	if err := SignalProcess(pid, Kill); err != nil {
		t.Fatalf("SignalProcess(Kill): %v", err)
	}
	_ = cmd.Wait()
	waitForGroup(t, pid, false)
}

func waitForGroup(t *testing.T, pgid int, wantAlive bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if GroupAlive(pgid) == wantAlive {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("group %d alive = %v, want %v", pgid, !wantAlive, wantAlive)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
