//go:build linux

package supervisor

import procgroup "localtrees/internal/proc"

// procStartTime is the kernel start-time token that proves a pid still belongs
// to the process we started. The parser lives in internal/proc so every
// process-group primitive has one home.
func procStartTime(pid int) (string, bool) {
	return procgroup.StartTime(pid)
}
