//go:build !linux

package proc

// StartTime has no portable equivalent outside Linux, so adoption is disabled
// there: a record is never trusted without a start-time token.
func StartTime(pid int) (string, bool) {
	return "", false
}
