//go:build unix

package proc

import "syscall"

// NewGroupAttr puts a child in its own process group, so a group signal never
// reaches the caller's group.
func NewGroupAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}

// DetachedAttr detaches a child into its own session, so it survives the
// terminal that started it.
func DetachedAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true}
}

// GroupAlive reports whether any process in the group still exists. EPERM
// means the group exists but belongs to another user, which still counts as
// alive: we must not assume it is gone.
func GroupAlive(pgid int) bool {
	if pgid <= 0 {
		return false
	}
	err := syscall.Kill(-pgid, 0)
	return err == nil || err == syscall.EPERM
}

// SignalGroup sends sig to every process in the group.
func SignalGroup(pgid int, sig Signal) error {
	if pgid <= 0 {
		return ErrUnsupported
	}
	return syscall.Kill(-pgid, native(sig))
}

// SignalProcess sends sig to one process. The daemon itself is a session
// leader, but a restart still targets that exact pid.
func SignalProcess(pid int, sig Signal) error {
	if pid <= 0 {
		return ErrUnsupported
	}
	return syscall.Kill(pid, native(sig))
}

func native(sig Signal) syscall.Signal {
	if sig == Kill {
		return syscall.SIGKILL
	}
	return syscall.SIGTERM
}
