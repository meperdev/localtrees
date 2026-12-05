package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The systemd unit is a generated artifact: compare the exact text so a stray
// whitespace or a dropped directive is caught before it reaches the user.
func TestRenderSystemdUnit(t *testing.T) {
	got := renderSystemdUnit("/home/u/.local/bin/localtrees", "/home/u/.config/localtrees")
	want := `[Unit]
Description=LocalTrees local hostname router
After=network.target

[Service]
ExecStart=/home/u/.local/bin/localtrees serve --config /home/u/.config/localtrees
Restart=on-failure
KillMode=process
EnvironmentFile=-%h/.config/localtrees/env

[Install]
WantedBy=default.target
`
	if got != want {
		t.Fatalf("systemd unit mismatch:\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
}

// ExecStart arguments with spaces must stay one argv element.
func TestRenderSystemdUnitQuotesPathsWithSpaces(t *testing.T) {
	got := renderSystemdUnit("/home/u/My Apps/localtrees", "/home/u/My Config/localtrees")
	want := `ExecStart="/home/u/My Apps/localtrees" serve --config "/home/u/My Config/localtrees"`
	if !strings.Contains(got, want) {
		t.Fatalf("unit does not quote paths with spaces:\n%s", got)
	}
}

func TestRenderLaunchAgent(t *testing.T) {
	got := renderLaunchAgent(
		"/home/u/.local/bin/localtrees",
		"/home/u/.config/localtrees",
		"/run/user/1000/localtrees/daemon.log",
	)
	want := `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>dev.localtrees.daemon</string>
	<key>ProgramArguments</key>
	<array>
		<string>/home/u/.local/bin/localtrees</string>
		<string>serve</string>
		<string>--config</string>
		<string>/home/u/.config/localtrees</string>
	</array>
	<key>KeepAlive</key>
	<true/>
	<key>AbandonProcessGroup</key>
	<true/>
	<key>RunAtLoad</key>
	<true/>
	<key>StandardOutPath</key>
	<string>/run/user/1000/localtrees/daemon.log</string>
	<key>StandardErrorPath</key>
	<string>/run/user/1000/localtrees/daemon.log</string>
</dict>
</plist>
`
	if got != want {
		t.Fatalf("launch agent mismatch:\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
}

func TestServiceInstallPaths(t *testing.T) {
	if got, want := systemdUserUnitPath("", "/home/u"), "/home/u/.config/systemd/user/localtrees.service"; got != want {
		t.Fatalf("systemdUserUnitPath(default) = %q, want %q", got, want)
	}
	if got, want := systemdUserUnitPath("/xdg", "/home/u"), "/xdg/systemd/user/localtrees.service"; got != want {
		t.Fatalf("systemdUserUnitPath(xdg) = %q, want %q", got, want)
	}
	if got, want := launchAgentPath("/home/u"), "/home/u/Library/LaunchAgents/dev.localtrees.daemon.plist"; got != want {
		t.Fatalf("launchAgentPath = %q, want %q", got, want)
	}
}

// captureStdout runs fn and returns everything it wrote to os.Stdout. The
// defer restores stdout even when fn calls t.Fatalf (runtime.Goexit runs
// defers).
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	os.Stdout = w
	defer func() { os.Stdout = old }()
	fn()
	_ = w.Close()
	out, readErr := io.ReadAll(r)
	_ = r.Close()
	if readErr != nil {
		t.Fatalf("read stdout: %v", readErr)
	}
	return string(out)
}

func TestServiceLinuxInstallWritesUnitAndPrintsEnable(t *testing.T) {
	home := t.TempDir()
	xdg := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", xdg)

	out := captureStdout(t, func() {
		if err := serviceLinux("install", "/opt/localtrees", "/cfg", false); err != nil {
			t.Fatalf("install: %v", err)
		}
	})
	path := systemdUserUnitPath(xdg, home)
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read unit: %v", err)
	}
	if string(got) != renderSystemdUnit("/opt/localtrees", "/cfg") {
		t.Fatalf("unit content mismatch:\n%s", got)
	}
	if !strings.Contains(out, systemdEnableCommand()) {
		t.Errorf("install did not print the enable command: %s", out)
	}
}

// The disable command runs/prints before the file disappears, so the unit is
// still there when systemd reads it.
func TestServiceLinuxUninstallPrintsDisableBeforeRemoving(t *testing.T) {
	home := t.TempDir()
	xdg := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", xdg)
	if err := serviceLinux("install", "/opt/localtrees", "/cfg", false); err != nil {
		t.Fatalf("install: %v", err)
	}
	path := systemdUserUnitPath(xdg, home)

	old := serviceExec
	existedAtRun := false
	serviceExec = func(string) error {
		_, err := os.Stat(path)
		existedAtRun = err == nil
		return nil
	}
	t.Cleanup(func() { serviceExec = old })

	out := captureStdout(t, func() {
		if err := serviceLinux("uninstall", "/opt/localtrees", "/cfg", true); err != nil {
			t.Fatalf("uninstall: %v", err)
		}
	})
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("unit still exists after uninstall: %v", err)
	}
	if !existedAtRun {
		t.Error("disable command ran after the unit was removed")
	}
	if !strings.Contains(out, systemdDisableCommand()) {
		t.Errorf("uninstall did not print the disable command: %s", out)
	}
}

func TestServiceLinuxUninstallNotInstalledIsExplicit(t *testing.T) {
	home := t.TempDir()
	xdg := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", xdg)

	out := captureStdout(t, func() {
		if err := serviceLinux("uninstall", "/opt/localtrees", "/cfg", false); err != nil {
			t.Fatalf("uninstall on a clean machine: %v", err)
		}
	})
	if !strings.Contains(out, "no instalado") {
		t.Errorf("uninstall did not say the autostart was not installed: %s", out)
	}
}

func TestServiceDarwinInstallCreatesLogRuntimeDir(t *testing.T) {
	home := t.TempDir()
	runtimeBase := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_RUNTIME_DIR", runtimeBase)

	out := captureStdout(t, func() {
		if err := serviceDarwin("install", "/opt/localtrees", "/cfg", false); err != nil {
			t.Fatalf("install: %v", err)
		}
	})
	plist := launchAgentPath(home)
	raw, err := os.ReadFile(plist)
	if err != nil {
		t.Fatalf("read plist: %v", err)
	}
	logPath := filepath.Join(runtimeDir(), "daemon.log")
	if !strings.Contains(string(raw), logPath) {
		t.Errorf("plist does not point the log at %s:\n%s", logPath, raw)
	}
	fi, err := os.Stat(runtimeDir())
	if err != nil {
		t.Fatalf("runtime dir for the LaunchAgent log was not created: %v", err)
	}
	if !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Fatalf("runtime dir = %v mode %o, want a 0700 directory", fi.IsDir(), fi.Mode().Perm())
	}
	if !strings.Contains(out, "'"+plist+"'") {
		t.Errorf("bootstrap command does not quote the plist path: %s", out)
	}
}

func TestLaunchctlCommandsQuoteThePlist(t *testing.T) {
	plist := "/Users/a b/Library/LaunchAgents/dev.localtrees.daemon.plist"
	if got, want := launchctlBootstrapCommand(501, plist), "launchctl bootstrap gui/501 '"+plist+"'"; got != want {
		t.Errorf("bootstrap = %q, want %q", got, want)
	}
	if got, want := launchctlBootoutCommand(501, plist), "launchctl bootout gui/501 '"+plist+"'"; got != want {
		t.Errorf("bootout = %q, want %q", got, want)
	}
	quoted := launchctlBootoutCommand(501, "/tmp/it's.plist")
	if want := `'/tmp/it'\''s.plist'`; !strings.Contains(quoted, want) {
		t.Errorf("bootout = %q, want the embedded quote escaped as %q", quoted, want)
	}
}

// status reports file presence and, on Linux with systemctl available, prints
// the read-only is-enabled/is-active output. The fake runner proves no real
// systemctl is executed.
func TestServiceStatusLinuxReportsPresenceAndSystemctl(t *testing.T) {
	path := filepath.Join(t.TempDir(), "localtrees.service")
	if err := os.WriteFile(path, []byte("unit"), 0o644); err != nil {
		t.Fatalf("write unit: %v", err)
	}
	var calls []string
	oldLookup, oldRun := serviceCommandLookup, serviceCommandRun
	serviceCommandLookup = func(string) (string, error) { return "/usr/bin/systemctl", nil }
	serviceCommandRun = func(_ context.Context, name string, args ...string) (string, error) {
		calls = append(calls, name+" "+strings.Join(args, " "))
		switch args[2] {
		case "is-enabled":
			return "enabled\n", nil
		default:
			return "active\n", nil
		}
	}
	t.Cleanup(func() { serviceCommandLookup, serviceCommandRun = oldLookup, oldRun })

	out := captureStdout(t, func() {
		if err := printServiceStatus(path, "linux"); err != nil {
			t.Fatalf("status: %v", err)
		}
	})
	for _, want := range []string{"presencia", "enabled", "active", "systemctl --user is-enabled localtrees", "systemctl --user is-active localtrees"} {
		if !strings.Contains(out, want) {
			t.Errorf("status output does not contain %q: %s", want, out)
		}
	}
	if len(calls) != 2 {
		t.Errorf("systemctl calls = %v, want exactly is-enabled and is-active", calls)
	}
}

func TestServiceStatusWithoutSystemctlOnlyReportsPresence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "localtrees.service")
	oldLookup, oldRun := serviceCommandLookup, serviceCommandRun
	serviceCommandLookup = func(string) (string, error) { return "", os.ErrNotExist }
	serviceCommandRun = func(context.Context, string, ...string) (string, error) {
		t.Fatal("systemctl ran without being available")
		return "", nil
	}
	t.Cleanup(func() { serviceCommandLookup, serviceCommandRun = oldLookup, oldRun })

	out := captureStdout(t, func() {
		if err := printServiceStatus(path, "linux"); err != nil {
			t.Fatalf("status: %v", err)
		}
	})
	if !strings.Contains(out, "no instalado") || !strings.Contains(out, "presencia") {
		t.Errorf("status does not report file presence explicitly: %s", out)
	}
}

// A hung systemctl must not hang `service status`: each probe is bounded and a
// timeout prints the presence line plus an explicit message, still exiting 0.
func TestServiceStatusSystemctlTimeout(t *testing.T) {
	path := filepath.Join(t.TempDir(), "localtrees.service")
	if err := os.WriteFile(path, []byte("unit"), 0o644); err != nil {
		t.Fatalf("write unit: %v", err)
	}
	oldLookup, oldRun, oldTimeout := serviceCommandLookup, serviceCommandRun, serviceProbeTimeout
	serviceCommandLookup = func(string) (string, error) { return "/usr/bin/systemctl", nil }
	serviceProbeTimeout = 50 * time.Millisecond
	serviceCommandRun = func(ctx context.Context, _ string, _ ...string) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	}
	t.Cleanup(func() {
		serviceCommandLookup, serviceCommandRun, serviceProbeTimeout = oldLookup, oldRun, oldTimeout
	})

	start := time.Now()
	out := captureStdout(t, func() {
		if err := printServiceStatus(path, "linux"); err != nil {
			t.Fatalf("status: %v", err)
		}
	})
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("status took %s with a 50ms probe timeout", elapsed)
	}
	for _, want := range []string{"presencia", "systemctl no respondió"} {
		if !strings.Contains(out, want) {
			t.Errorf("output does not contain %q: %s", want, out)
		}
	}
}

// A failing disable command keeps the unit file so the user can retry: removing
// it anyway would leave systemd pointing at a file that no longer exists.
func TestServiceLinuxUninstallNowKeepsFileWhenDisableFails(t *testing.T) {
	home := t.TempDir()
	xdg := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", xdg)
	if err := serviceLinux("install", "/opt/localtrees", "/cfg", false); err != nil {
		t.Fatalf("install: %v", err)
	}
	path := systemdUserUnitPath(xdg, home)

	old := serviceExec
	serviceExec = func(string) error { return errors.New("systemctl failed") }
	t.Cleanup(func() { serviceExec = old })

	var err error
	_ = captureStdout(t, func() {
		err = serviceLinux("uninstall", "/opt/localtrees", "/cfg", true)
	})
	if err == nil {
		t.Fatal("uninstall returned nil after the disable command failed")
	}
	if _, statErr := os.Stat(path); statErr != nil {
		t.Fatalf("unit was removed after a failed disable: %v", statErr)
	}
}
