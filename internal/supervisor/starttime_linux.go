//go:build linux

package supervisor

import (
	"os"
	"strconv"
	"strings"
)

// procStartTime returns field 22 of /proc/<pid>/stat, the process start time in
// clock ticks since boot. Together with the pid it identifies one process even
// after a restart recycles the numeric pid.
func procStartTime(pid int) (string, bool) {
	if pid <= 0 {
		return "", false
	}
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return "", false
	}
	// The command name is in parentheses and may contain spaces; everything
	// after the last ')' is the fixed-shape field list starting at field 3.
	s := string(raw)
	i := strings.LastIndexByte(s, ')')
	if i < 0 || i+1 >= len(s) {
		return "", false
	}
	fields := strings.Fields(s[i+1:])
	// Field 22 is fields[19] because fields[0] is field 3 (the state).
	if len(fields) < 20 {
		return "", false
	}
	return fields[19], true
}
