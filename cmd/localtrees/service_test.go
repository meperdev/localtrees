package main

import (
	"strings"
	"testing"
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
