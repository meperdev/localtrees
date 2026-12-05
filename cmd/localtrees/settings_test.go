package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// resolvePort is the pure precedence chain: explicit --port, then a valid
// LOCALTREES_PORT, then the persisted setting, then the default. Only the
// default is not explicit, so a client that asked for nothing can adopt the
// port the running daemon already owns.
func TestResolvePort(t *testing.T) {
	stored := func(port int, ok bool) func() (int, bool) {
		return func() (int, bool) { return port, ok }
	}
	cases := []struct {
		name       string
		flagSet    bool
		flagPort   int
		env        string
		settings   func() (int, bool)
		want       int
		explicit   bool
		wantSource string
		wantErr    bool
	}{
		{name: "flag wins", flagSet: true, flagPort: 9000, env: "8080", settings: stored(7070, true), want: 9000, explicit: true, wantSource: "flag"},
		{name: "explicit port zero is an error", flagSet: true, flagPort: 0, env: "8080", settings: stored(7070, true), wantErr: true},
		{name: "explicit port over max is an error", flagSet: true, flagPort: 70000, wantErr: true},
		{name: "explicit negative port is an error", flagSet: true, flagPort: -1, wantErr: true},
		{name: "env wins over settings", env: "8080", settings: stored(7070, true), want: 8080, explicit: true, wantSource: "env"},
		{name: "invalid env ignored", env: "0", settings: stored(7070, true), want: 7070, explicit: true, wantSource: "settings"},
		{name: "non numeric env ignored", env: "abc", settings: stored(7070, true), want: 7070, explicit: true, wantSource: "settings"},
		{name: "settings used", settings: stored(9090, true), want: 9090, explicit: true, wantSource: "settings"},
		{name: "invalid settings ignored", settings: stored(70000, true), want: 7080, explicit: false, wantSource: "default"},
		{name: "default", want: 7080, explicit: false, wantSource: "default"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, explicit, source, err := resolvePort(tc.flagSet, tc.flagPort, tc.env, tc.settings)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("resolvePort = (%d, %v, %q, nil), want an out-of-range error", got, explicit, source)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolvePort returned %v, want nil", err)
			}
			if got != tc.want || explicit != tc.explicit || source != tc.wantSource {
				t.Fatalf("resolvePort = (%d, %v, %q), want (%d, %v, %q)", got, explicit, source, tc.want, tc.explicit, tc.wantSource)
			}
		})
	}
}

// `config get port` prints the saved setting on the first line and, only when a
// flag or LOCALTREES_PORT overrides it, the effective port and source on a
// second line. Without a setting it says so explicitly instead of pretending
// 7080 was stored.
func TestConfigGetPortShowsSavedAndEffective(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("LOCALTREES_PORT", "")

	out := captureStdout(t, func() {
		if err := cmdConfig([]string{"get", "port"}); err != nil {
			t.Fatalf("config get port: %v", err)
		}
	})
	if out != "sin configurar (default 7080)\n" {
		t.Fatalf("config get port without a setting = %q, want the explicit default", out)
	}

	if err := writeSettingsPort(8083); err != nil {
		t.Fatalf("writeSettingsPort: %v", err)
	}
	out = captureStdout(t, func() {
		if err := cmdConfig([]string{"get", "port"}); err != nil {
			t.Fatalf("config get port: %v", err)
		}
	})
	if out != "8083\n" {
		t.Fatalf("config get port = %q, want just the saved setting", out)
	}

	t.Run("env override", func(t *testing.T) {
		t.Setenv("XDG_STATE_HOME", t.TempDir())
		if err := writeSettingsPort(8083); err != nil {
			t.Fatalf("writeSettingsPort: %v", err)
		}
		t.Setenv("LOCALTREES_PORT", "9090")
		out := captureStdout(t, func() {
			if err := cmdConfig([]string{"get", "port"}); err != nil {
				t.Fatalf("config get port: %v", err)
			}
		})
		for _, want := range []string{"8083\n", "efectivo 9090", "fuente: env"} {
			if !strings.Contains(out, want) {
				t.Errorf("output = %q, want it to contain %q", out, want)
			}
		}
	})

	t.Run("flag override", func(t *testing.T) {
		t.Setenv("XDG_STATE_HOME", t.TempDir())
		if err := writeSettingsPort(8083); err != nil {
			t.Fatalf("writeSettingsPort: %v", err)
		}
		t.Setenv("LOCALTREES_PORT", "")
		out := captureStdout(t, func() {
			if err := cmdConfig([]string{"--port", "9091", "get", "port"}); err != nil {
				t.Fatalf("config get port: %v", err)
			}
		})
		for _, want := range []string{"8083\n", "efectivo 9091", "fuente: flag"} {
			if !strings.Contains(out, want) {
				t.Errorf("output = %q, want it to contain %q", out, want)
			}
		}
	})
}

// The settings file lives outside the project config dir so it never collides
// with <project>.json. It is written atomically with 0600 in a 0700 dir, and a
// rewrite replaces the value without leaving a temp file behind.
func TestSettingsRoundTrip(t *testing.T) {
	base := t.TempDir()
	t.Setenv("XDG_STATE_HOME", base)

	if err := writeSettingsPort(8081); err != nil {
		t.Fatalf("writeSettingsPort: %v", err)
	}
	if got, ok := readSettingsPort(); !ok || got != 8081 {
		t.Fatalf("readSettingsPort = (%d, %v), want (8081, true)", got, ok)
	}

	fi, err := os.Stat(settingsPath())
	if err != nil {
		t.Fatalf("stat settings: %v", err)
	}
	if got := fi.Mode().Perm(); got != 0o600 {
		t.Fatalf("settings mode = %04o, want 0600", got)
	}
	di, err := os.Stat(filepath.Join(base, "localtrees"))
	if err != nil {
		t.Fatalf("stat settings dir: %v", err)
	}
	if got := di.Mode().Perm(); got != 0o700 {
		t.Fatalf("settings dir mode = %04o, want 0700", got)
	}

	if err := writeSettingsPort(8082); err != nil {
		t.Fatalf("rewrite settings: %v", err)
	}
	if got, ok := readSettingsPort(); !ok || got != 8082 {
		t.Fatalf("readSettingsPort after rewrite = (%d, %v), want (8082, true)", got, ok)
	}
	entries, err := os.ReadDir(filepath.Join(base, "localtrees"))
	if err != nil {
		t.Fatalf("read settings dir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "settings.json" {
		t.Fatalf("settings dir has %v, want only settings.json", entries)
	}
}

func TestConfigSetPortWritesSettings(t *testing.T) {
	base := t.TempDir()
	t.Setenv("XDG_STATE_HOME", base)
	t.Setenv("LOCALTREES_PORT", "")

	if err := cmdConfig([]string{"set", "port", "8083"}); err != nil {
		t.Fatalf("cmdConfig set port 8083: %v", err)
	}
	if got, ok := readSettingsPort(); !ok || got != 8083 {
		t.Fatalf("readSettingsPort = (%d, %v), want (8083, true)", got, ok)
	}
}

func TestConfigSetPortRejectsOutOfRange(t *testing.T) {
	base := t.TempDir()
	t.Setenv("XDG_STATE_HOME", base)

	for _, raw := range []string{"0", "70000"} {
		t.Run(raw, func(t *testing.T) {
			if err := cmdConfig([]string{"set", "port", raw}); err == nil {
				t.Fatalf("cmdConfig set port %s accepted an invalid port", raw)
			}
		})
	}
	if _, ok := readSettingsPort(); ok {
		t.Fatal("invalid config set wrote a settings file")
	}
}

// An explicit out-of-range --port must fail before the daemon is contacted or
// any listener is opened, not quietly fall back to the default.
func TestCmdServeRejectsOutOfRangePort(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	err := cmdServe([]string{"--port", "70000"})
	if err == nil {
		t.Fatal("cmdServe accepted --port 70000")
	}
	if !strings.Contains(err.Error(), "fuera de rango") {
		t.Fatalf("error = %v, want a Spanish out-of-range message", err)
	}
}

// Port 80 is opt-in: the command prints the one-time sysctl hint and the file
// that persists it, and never runs sudo or writes /etc itself.
func TestConfigSetPort80PrintsSysctlHint(t *testing.T) {
	base := t.TempDir()
	t.Setenv("XDG_STATE_HOME", base)

	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	os.Stdout = w
	err = cmdConfig([]string{"set", "port", "80"})
	_ = w.Close()
	os.Stdout = old
	if err != nil {
		t.Fatalf("cmdConfig set port 80: %v", err)
	}
	out, err := io.ReadAll(r)
	_ = r.Close()
	if err != nil {
		t.Fatalf("read stdout: %v", err)
	}
	for _, want := range []string{
		"sysctl -w net.ipv4.ip_unprivileged_port_start=80",
		"/etc/sysctl.d/",
	} {
		if !strings.Contains(string(out), want) {
			t.Errorf("hint does not mention %q: %s", want, out)
		}
	}
}
