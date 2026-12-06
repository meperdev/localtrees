//go:build !linux

package supervisor

import procgroup "localtrees/internal/proc"

// procStartTime has no portable equivalent outside Linux, so adoption is
// disabled there: a record is never trusted without a start-time token.
func procStartTime(pid int) (string, bool) {
	return procgroup.StartTime(pid)
}
