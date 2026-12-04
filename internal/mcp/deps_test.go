package mcp

import (
	"os/exec"
	"strings"
	"testing"
)

// TestOnlyMCPImportsTheSDK keeps the dependency surface honest: the daemon and
// the rest of the binary stay on the standard library, and the go-sdk is
// confined to this package so an upgrade can only change the contract here.
func TestOnlyMCPImportsTheSDK(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go is not on PATH")
	}
	pkgs := []string{
		"./internal/daemon",
		"./internal/router",
		"./internal/supervisor",
		"./internal/ports",
		"./internal/docker",
		"./internal/worktree",
		"./internal/config",
		"./internal/client",
		"./internal/ui",
	}
	args := append([]string{"list", "-deps", "-f", "{{.ImportPath}}"}, pkgs...)
	cmd := exec.Command("go", args...)
	cmd.Dir = "../.." // module root, independent of the test's package dir
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	for _, imp := range strings.Fields(string(out)) {
		first := imp
		if i := strings.IndexByte(imp, '/'); i >= 0 {
			first = imp[:i]
		}
		if !strings.Contains(first, ".") {
			continue // standard library
		}
		if strings.HasPrefix(imp, "localtrees/") {
			continue // our own packages
		}
		t.Errorf("%s imports third-party package %q", strings.Join(pkgs, ", "), imp)
	}
}
