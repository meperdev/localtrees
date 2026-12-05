// Package proc wraps the process-group primitives localtrees needs so the rest
// of the tree stays portable: unix uses setpgid/setsid and group signals, and
// every other platform compiles against stubs.
package proc

import "errors"

// Signal is the portable subset of signals localtrees sends. Callers never
// need the platform-specific signal numbers.
type Signal int

const (
	// Term asks a process group to stop and gives it time to clean up.
	Term Signal = iota
	// Kill forces a process group to stop.
	Kill
)

// ErrUnsupported reports that process groups are not available on this
// platform.
var ErrUnsupported = errors.New("process groups are not supported on this platform")
