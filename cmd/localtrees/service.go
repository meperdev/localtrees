package main

import (
	"context"
	"encoding/xml"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// serviceGOOS is the platform the service subcommand acts on. It is a variable
// so a future test can pin the branch; today the golden tests target the pure
// renderers directly.
var serviceGOOS = runtime.GOOS

// launchAgentLabel is the reverse-DNS identity of the macOS LaunchAgent.
const launchAgentLabel = "dev.localtrees.daemon"

// cmdService installs, removes or reports the per-user autostart entry. It
// never runs a mutating systemctl or launchctl command unless --now is passed:
// printing the command keeps the user in control and works without a terminal.
// status may run the read-only systemctl is-enabled/is-active probes on Linux.
func cmdService(args []string) error {
	fs := flag.NewFlagSet("service", flag.ExitOnError)
	var cfg string
	fs.StringVar(&cfg, "config", "", "directorio de configs")
	now := fs.Bool("now", false, "ejecutar los comandos en vez de solo imprimirlos")

	// Accept the action before or after the flags: `service install --now` and
	// `service --now install` both work with the standard flag package.
	if len(args) > 0 && isServiceAction(args[0]) {
		args = append(args[1:], args[0])
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	rest := fs.Args()
	if len(rest) != 1 || !isServiceAction(rest[0]) {
		return errors.New("uso: localtrees service install|uninstall|status")
	}

	exe, err := os.Executable()
	if err != nil {
		return err
	}
	exe, err = filepath.Abs(exe)
	if err != nil {
		return err
	}
	c := common{config: cfg}

	switch serviceGOOS {
	case "linux":
		return serviceLinux(rest[0], exe, c.configDir(), *now)
	case "darwin":
		return serviceDarwin(rest[0], exe, c.configDir(), *now)
	default:
		return errors.New("el autoarranque solo existe en Linux y macOS; en Windows usá WSL2 (ver README)")
	}
}

func isServiceAction(s string) bool {
	switch s {
	case "install", "uninstall", "status":
		return true
	}
	return false
}

// serviceExec runs a mutating service command the command already printed.
// Tests replace it so install/uninstall never touch a real init system.
var serviceExec = func(cmdline string) error {
	cmd := exec.Command("sh", "-c", cmdline)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// serviceProbeTimeout bounds each read-only status probe: a hung systemctl or
// launchctl must never hang `service status`. It is a variable so a test can
// shrink it instead of waiting three seconds.
var serviceProbeTimeout = 3 * time.Second

// serviceCommandLookup and serviceCommandRun isolate the read-only status
// probes. Linux tests inject both so they never execute systemctl.
var (
	serviceCommandLookup = exec.LookPath
	serviceCommandRun    = func(ctx context.Context, name string, args ...string) (string, error) {
		out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
		return string(out), err
	}
)

func serviceLinux(action, exe, cfgDir string, now bool) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	path := systemdUserUnitPath(os.Getenv("XDG_CONFIG_HOME"), home)

	switch action {
	case "install":
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(path, []byte(renderSystemdUnit(exe, cfgDir)), 0o644); err != nil {
			return err
		}
		cmdline := systemdEnableCommand()
		fmt.Printf("localtrees: unidad systemd escrita en %s\n", path)
		fmt.Println(cmdline)
		if now {
			return runServiceCommand(cmdline)
		}
		return nil
	case "uninstall":
		if _, err := os.Stat(path); os.IsNotExist(err) {
			fmt.Printf("localtrees: autoarranque no instalado (%s no existe)\n", path)
			return nil
		} else if err != nil {
			return err
		}
		// Disable before removing: systemd has to read the unit while it
		// still exists.
		cmdline := systemdDisableCommand()
		fmt.Println(cmdline)
		if now {
			if err := runServiceCommand(cmdline); err != nil {
				return err
			}
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		fmt.Printf("localtrees: unidad systemd eliminada (%s)\n", path)
		return nil
	case "status":
		return printServiceStatus(path, "linux")
	}
	return nil
}

func serviceDarwin(action, exe, cfgDir string, now bool) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	path := launchAgentPath(home)
	logPath := filepath.Join(runtimeDir(), "daemon.log")

	switch action {
	case "install":
		// The LaunchAgent writes its log into the runtime dir; launchd will
		// not create it, so install must prepare it before the plist points
		// there.
		if err := secureDir(runtimeDir()); err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(path, []byte(renderLaunchAgent(exe, cfgDir, logPath)), 0o644); err != nil {
			return err
		}
		cmdline := launchctlBootstrapCommand(userID(), path)
		fmt.Printf("localtrees: LaunchAgent escrito en %s\n", path)
		fmt.Println(cmdline)
		if now {
			return runServiceCommand(cmdline)
		}
		return nil
	case "uninstall":
		if _, err := os.Stat(path); os.IsNotExist(err) {
			fmt.Printf("localtrees: autoarranque no instalado (%s no existe)\n", path)
			return nil
		} else if err != nil {
			return err
		}
		// Boot out before removing: launchd needs the plist to unload it.
		cmdline := launchctlBootoutCommand(userID(), path)
		fmt.Println(cmdline)
		if now {
			if err := runServiceCommand(cmdline); err != nil {
				return err
			}
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		fmt.Printf("localtrees: LaunchAgent eliminado (%s)\n", path)
		return nil
	case "status":
		return printServiceStatus(path, "darwin")
	}
	return nil
}

// printServiceStatus reports file presence explicitly. On Linux, when the
// systemctl binary exists, it also prints the read-only is-enabled/is-active
// output: presence alone does not mean the unit is loaded.
func printServiceStatus(path, goos string) error {
	if _, err := os.Stat(path); err == nil {
		fmt.Printf("localtrees: autoarranque instalado en %s (reporta presencia de archivo; no verifica que esté cargado)\n", path)
	} else if !os.IsNotExist(err) {
		return err
	} else {
		fmt.Printf("localtrees: autoarranque no instalado (%s no existe; solo se reporta presencia de archivo)\n", path)
	}

	if goos == "linux" {
		if _, err := serviceCommandLookup("systemctl"); err == nil {
			printSystemctlStatus("is-enabled")
			printSystemctlStatus("is-active")
		}
	}
	return nil
}

func printSystemctlStatus(verb string) {
	ctx, cancel := context.WithTimeout(context.Background(), serviceProbeTimeout)
	defer cancel()
	out, err := serviceCommandRun(ctx, "systemctl", "--user", verb, "localtrees")
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		fmt.Printf("  systemctl --user %s localtrees: systemctl no respondió\n", verb)
		return
	}
	text := strings.TrimSpace(out)
	if text == "" && err != nil {
		text = err.Error()
	}
	fmt.Printf("  systemctl --user %s localtrees: %s\n", verb, text)
}

// runServiceCommand executes a command the command already printed. Tests must
// never reach this path.
func runServiceCommand(cmdline string) error { return serviceExec(cmdline) }

// systemdUserUnitPath is the per-user unit location, honouring XDG_CONFIG_HOME.
func systemdUserUnitPath(xdgConfigHome, home string) string {
	base := xdgConfigHome
	if base == "" {
		base = filepath.Join(home, ".config")
	}
	return filepath.Join(base, "systemd", "user", "localtrees.service")
}

// launchAgentPath is the per-user LaunchAgent location on macOS.
func launchAgentPath(home string) string {
	return filepath.Join(home, "Library", "LaunchAgents", launchAgentLabel+".plist")
}

func systemdEnableCommand() string {
	return "systemctl --user daemon-reload && systemctl --user enable --now localtrees"
}

func systemdDisableCommand() string {
	return "systemctl --user disable --now localtrees"
}

func launchctlBootstrapCommand(uid int, plist string) string {
	return fmt.Sprintf("launchctl bootstrap gui/%d %s", uid, shellQuote(plist))
}

func launchctlBootoutCommand(uid int, plist string) string {
	return fmt.Sprintf("launchctl bootout gui/%d %s", uid, shellQuote(plist))
}

// shellQuote wraps a path in single quotes and escapes embedded single quotes
// with the POSIX backslash sequence, so a plist path with spaces is one
// argument and cannot break the command.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// renderSystemdUnit builds the user unit. `serve` resolves the port itself, so
// ExecStart never pins one; an existing :80 install keeps its port.
func renderSystemdUnit(exe, cfgDir string) string {
	return "[Unit]\n" +
		"Description=LocalTrees local hostname router\n" +
		"After=network.target\n" +
		"\n" +
		"[Service]\n" +
		"ExecStart=" + systemdArg(exe) + " serve --config " + systemdArg(cfgDir) + "\n" +
		"Restart=on-failure\n" +
		// Only the daemon is stopped on restart: its services keep running and
		// the next daemon adopts them (see supervisor adoption).
		"KillMode=process\n" +
		"EnvironmentFile=-%h/.config/localtrees/env\n" +
		"\n" +
		"[Install]\n" +
		"WantedBy=default.target\n"
}

// systemdArg quotes one ExecStart argument only when it needs it.
func systemdArg(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t\n\"'\\") {
		return s
	}
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	return `"` + r.Replace(s) + `"`
}

// renderLaunchAgent builds the LaunchAgent plist. KeepAlive restarts a crashed
// daemon and RunAtLoad starts it at login.
func renderLaunchAgent(exe, cfgDir, logPath string) string {
	return `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>` + xmlEscape(launchAgentLabel) + `</string>
	<key>ProgramArguments</key>
	<array>
		<string>` + xmlEscape(exe) + `</string>
		<string>serve</string>
		<string>--config</string>
		<string>` + xmlEscape(cfgDir) + `</string>
	</array>
	<key>KeepAlive</key>
	<true/>
	<key>AbandonProcessGroup</key>
	<true/>
	<key>RunAtLoad</key>
	<true/>
	<key>StandardOutPath</key>
	<string>` + xmlEscape(logPath) + `</string>
	<key>StandardErrorPath</key>
	<string>` + xmlEscape(logPath) + `</string>
</dict>
</plist>
`
}

// xmlEscape makes a path safe inside a plist string.
func xmlEscape(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}
