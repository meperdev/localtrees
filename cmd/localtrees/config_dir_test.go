package main

import (
	"os"
	"path/filepath"
	"testing"
)

// The rebrand keeps the canonical config under ~/.config/localtrees. Existing
// installs still point at ~/.config/devstack, so that directory is read as a
// fallback while the new one does not exist.
func TestConfigDirPrefersLocalTrees(t *testing.T) {
	base := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", base)
	t.Setenv("LOCALTREES_CONFIG", "")
	t.Setenv("DEVDATA_CONFIG", "")

	if err := os.MkdirAll(filepath.Join(base, "localtrees"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(base, "devstack"), 0o755); err != nil {
		t.Fatal(err)
	}

	got := (&common{}).configDir()
	want := filepath.Join(base, "localtrees")
	if got != want {
		t.Fatalf("configDir() = %q, want %q", got, want)
	}
}

func TestConfigDirFallsBackToLegacyDevstack(t *testing.T) {
	base := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", base)
	t.Setenv("LOCALTREES_CONFIG", "")
	t.Setenv("DEVDATA_CONFIG", "")

	if err := os.MkdirAll(filepath.Join(base, "devstack"), 0o755); err != nil {
		t.Fatal(err)
	}

	got := (&common{}).configDir()
	want := filepath.Join(base, "devstack")
	if got != want {
		t.Fatalf("configDir() = %q, want legacy fallback %q", got, want)
	}
}

func TestConfigDirDefaultsToLocalTrees(t *testing.T) {
	base := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", base)
	t.Setenv("LOCALTREES_CONFIG", "")
	t.Setenv("DEVDATA_CONFIG", "")

	got := (&common{}).configDir()
	want := filepath.Join(base, "localtrees")
	if got != want {
		t.Fatalf("configDir() = %q, want %q", got, want)
	}
}

func TestConfigDirHonoursOverrides(t *testing.T) {
	base := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", base)
	t.Setenv("LOCALTREES_CONFIG", "/tmp/localtrees-override")
	t.Setenv("DEVDATA_CONFIG", "/tmp/devdata-override")

	if got, want := (&common{}).configDir(), "/tmp/localtrees-override"; got != want {
		t.Fatalf("configDir() = %q, want explicit override %q", got, want)
	}

	t.Setenv("LOCALTREES_CONFIG", "")
	if got, want := (&common{}).configDir(), "/tmp/devdata-override"; got != want {
		t.Fatalf("configDir() = %q, want legacy env override %q", got, want)
	}

	if got, want := (&common{config: "/tmp/flag"}).configDir(), "/tmp/flag"; got != want {
		t.Fatalf("configDir() = %q, want flag override %q", got, want)
	}
}
