package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// testRoot is the isolated directory every test runs inside. TestMain sets it
// before any test starts; no test may read the real user environment.
var testRoot string

// TestMain isolates the whole package from the machine's real runtime, state,
// config and temp directories. Without it, a test that reaches a command such
// as serve can delete a live daemon's socket under /run/user/<uid>/localtrees.
func TestMain(m *testing.M) {
	root, err := os.MkdirTemp("", "localtrees-test-")
	if err != nil {
		panic("create isolated test root: " + err.Error())
	}
	testRoot = root

	dirs := map[string]string{
		"HOME":            filepath.Join(root, "home"),
		"XDG_RUNTIME_DIR": filepath.Join(root, "runtime"),
		"XDG_STATE_HOME":  filepath.Join(root, "state"),
		"XDG_CONFIG_HOME": filepath.Join(root, "config"),
		"TMPDIR":          filepath.Join(root, "tmp"),
	}
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			panic("create isolated dir " + dir + ": " + err.Error())
		}
	}
	// The canonical config dir must exist so configDir() takes it instead of
	// probing legacy locations.
	if err := os.MkdirAll(filepath.Join(dirs["XDG_CONFIG_HOME"], "localtrees"), 0o700); err != nil {
		panic("create isolated config dir: " + err.Error())
	}
	dirs["LOCALTREES_CONFIG"] = filepath.Join(dirs["XDG_CONFIG_HOME"], "localtrees")

	for name, value := range dirs {
		if err := os.Setenv(name, value); err != nil {
			panic("set " + name + ": " + err.Error())
		}
	}
	// These two would otherwise leak from the caller's shell into the tests.
	for _, name := range []string{"LOCALTREES_PORT", "DEVDATA_CONFIG"} {
		if err := os.Unsetenv(name); err != nil {
			panic("unset " + name + ": " + err.Error())
		}
	}

	code := m.Run()
	_ = os.RemoveAll(root)
	os.Exit(code)
}

// TestTestsNeverSeeTheRealRuntimeDir guards the isolation itself: a regression
// here is exactly what let a test delete the live daemon's socket.
func TestTestsNeverSeeTheRealRuntimeDir(t *testing.T) {
	if testRoot == "" {
		t.Fatal("TestMain did not set the isolated test root")
	}
	for _, got := range []string{runtimeDir(), socketPath()} {
		if strings.HasPrefix(got, "/run/user/") {
			t.Fatalf("%s points at the real per-user runtime dir", got)
		}
		rel, err := filepath.Rel(testRoot, got)
		if err != nil {
			t.Fatalf("rel %s against %s: %v", got, testRoot, err)
		}
		if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			t.Fatalf("%s is outside the isolated root %s", got, testRoot)
		}
	}
	if !strings.HasPrefix(socketPath(), runtimeDir()+string(filepath.Separator)) {
		t.Fatalf("socket %s is not inside runtime dir %s", socketPath(), runtimeDir())
	}
}

// Per-test overrides must keep working on top of the package-wide isolation.
func TestPerTestRuntimeOverride(t *testing.T) {
	alt := filepath.Join(t.TempDir(), "other-runtime")
	t.Setenv("XDG_RUNTIME_DIR", alt)
	if got := runtimeDir(); got != filepath.Join(alt, "localtrees") {
		t.Fatalf("runtimeDir() = %s, want it under the per-test override %s", got, alt)
	}
}
