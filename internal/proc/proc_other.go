//go:build !unix

package proc

import "syscall"

// NewGroupAttr has no process-group support outside unix; empty attributes keep
// callers compiling.
func NewGroupAttr() *syscall.SysProcAttr { return &syscall.SysProcAttr{} }

// DetachedAttr has no setsid outside unix; empty attributes keep callers
// compiling.
func DetachedAttr() *syscall.SysProcAttr { return &syscall.SysProcAttr{} }

// GroupAlive always reports false: there are no process groups to observe.
func GroupAlive(pgid int) bool { return false }

// SignalGroup is unsupported outside unix.
func SignalGroup(pgid int, sig Signal) error { return ErrUnsupported }

// SignalProcess is unsupported outside unix.
func SignalProcess(pid int, sig Signal) error { return ErrUnsupported }
