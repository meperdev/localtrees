package main

import (
	"strings"
	"testing"
)

func TestDownFlagsConflict(t *testing.T) {
	cases := []struct {
		name    string
		all     bool
		pathSet bool
		want    string
	}{
		{"both set", true, true, "--all y --path son excluyentes: --all baja todos los worktrees"},
		{"all only", true, false, ""},
		{"path only", false, true, ""},
		{"neither", false, false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := downFlagsConflict(tc.all, tc.pathSet)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("err = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("err = nil, want %q", tc.want)
			}
			if err.Error() != tc.want {
				t.Fatalf("err = %q, want %q", err, tc.want)
			}
		})
	}
}

// The conflict must be rejected before ensureDaemon: no socket, no daemon spawn.
func TestCmdDownAllWithPathFailsBeforeDaemon(t *testing.T) {
	err := cmdDown([]string{"--all", "--path", "/tmp"})
	if err == nil {
		t.Fatal("expected an error for --all with --path")
	}
	if !strings.Contains(err.Error(), "--all y --path son excluyentes") {
		t.Fatalf("err = %q, want the conflict message", err)
	}
}
