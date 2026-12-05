package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	// defaultPort is the unprivileged proxy port. Port 80 is opt-in because it
	// needs root (or sysctl) on every OS and does not survive a rebuild.
	defaultPort = 7080
	minPort     = 1
	maxPort     = 65535
)

// settings is the persisted identity of the proxy port. It lives in
// $XDG_STATE_HOME/localtrees/settings.json, outside the project config dir so
// it never collides with <project>.json, and outside the runtime dir so it
// survives a reboot.
type settings struct {
	Port int `json:"port"`
}

func settingsPath() string {
	base := os.Getenv("XDG_STATE_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		base = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(base, "localtrees", "settings.json")
}

// readSettingsPort returns the persisted port. A missing, unreadable or
// malformed file is simply "no setting": the caller falls back to the default
// instead of failing every command on a broken state file.
func readSettingsPort() (int, bool) {
	path := settingsPath()
	if path == "" {
		return 0, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	var s settings
	if err := json.Unmarshal(data, &s); err != nil {
		return 0, false
	}
	if !validPort(s.Port) {
		return 0, false
	}
	return s.Port, true
}

// writeSettingsPort replaces the setting atomically: the JSON is written to a
// temp file in the same directory, fsynced, and renamed over the target, so a
// crash never leaves a half-written settings file.
func writeSettingsPort(port int) error {
	if !validPort(port) {
		return fmt.Errorf("el puerto debe ser un número entre %d y %d", minPort, maxPort)
	}
	path := settingsPath()
	if path == "" {
		return errors.New("no pude resolver el directorio de estado (definí HOME o XDG_STATE_HOME)")
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// MkdirAll honours the umask; force the mode the setting directory needs.
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}

	f, err := os.CreateTemp(dir, ".settings-*.json")
	if err != nil {
		return err
	}
	tmp := f.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmp)
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	if err := json.NewEncoder(f).Encode(settings{Port: port}); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// resolvePort is the precedence chain:
//
//	--port (when explicitly set) > LOCALTREES_PORT > settings file > default
//
// It also returns the winning source (flag|env|settings|default) so doctor can
// display it without re-deriving the precedence. Only the default is
// non-explicit. A client that asked for nothing is allowed to adopt the port a
// running daemon already owns; an explicit request (flag, env or saved setting)
// is not overridden. An explicit --port outside 1..65535 is an error instead of
// a silent fallback; an invalid LOCALTREES_PORT is ignored with a warning.
func resolvePort(flagSet bool, flagPort int, env string, stored func() (int, bool)) (port int, explicit bool, source string, err error) {
	if flagSet {
		if !validPort(flagPort) {
			return 0, false, "", fmt.Errorf("--port %d fuera de rango (1-65535)", flagPort)
		}
		return flagPort, true, "flag", nil
	}
	if env != "" {
		if n, parseErr := strconv.Atoi(strings.TrimSpace(env)); parseErr == nil && validPort(n) {
			return n, true, "env", nil
		}
		fmt.Fprintf(os.Stderr, "localtrees: ignoro LOCALTREES_PORT=%q (fuera de rango 1-65535)\n", env)
	}
	if stored != nil {
		if n, ok := stored(); ok && validPort(n) {
			return n, true, "settings", nil
		}
	}
	return defaultPort, false, "default", nil
}

func validPort(port int) bool { return port >= minPort && port <= maxPort }

// resolveProxyPort fills common.port and common.portExplicit from the real
// environment. It is idempotent so a caller can adopt the running daemon's
// port afterwards and still resolve again without losing it. Callers must
// fail before touching the daemon when it returns an error.
func (c *common) resolveProxyPort() (int, bool, error) {
	if c.portResolved {
		return c.port, c.portExplicit, nil
	}
	flagSet := false
	if c.fs != nil {
		c.fs.Visit(func(f *flag.Flag) {
			if f.Name == "port" {
				flagSet = true
			}
		})
	}
	port, explicit, source, err := resolvePort(flagSet, c.port, os.Getenv("LOCALTREES_PORT"), readSettingsPort)
	if err != nil {
		return 0, false, err
	}
	c.port, c.portExplicit, c.portSource = port, explicit, source
	c.portResolved = true
	return c.port, c.portExplicit, nil
}

const privilegedPortHint = `Para escuchar en :80 sin sudo, habilitá el puerto una sola vez:
  sudo sysctl -w net.ipv4.ip_unprivileged_port_start=80
Para que sobreviva al reboot, agregá esa línea en un archivo de /etc/sysctl.d/
(por ejemplo /etc/sysctl.d/90-localtrees.conf).
`

// cmdConfig persists the proxy port. `set port 80` only prints the sysctl
// command: LocalTrees never runs sudo and never touches /etc.
func cmdConfig(args []string) error {
	fs := flag.NewFlagSet("config", flag.ExitOnError)
	portFlag := fs.Int("port", 0, "puerto para mostrar el efectivo en `config get port`")
	if err := fs.Parse(args); err != nil {
		return err
	}
	rest := fs.Args()
	if len(rest) == 0 {
		return errors.New("uso: localtrees config get port | localtrees config set port N")
	}
	switch rest[0] {
	case "get":
		if len(rest) != 2 || rest[1] != "port" {
			return errors.New("uso: localtrees config get port")
		}
		if saved, ok := readSettingsPort(); ok {
			fmt.Println(saved)
		} else {
			fmt.Printf("sin configurar (default %d)\n", defaultPort)
		}
		flagSet := false
		fs.Visit(func(f *flag.Flag) {
			if f.Name == "port" {
				flagSet = true
			}
		})
		port, _, source, err := resolvePort(flagSet, *portFlag, os.Getenv("LOCALTREES_PORT"), readSettingsPort)
		if err != nil {
			return err
		}
		if source == "env" || source == "flag" {
			fmt.Printf("efectivo %d (fuente: %s)\n", port, source)
		}
		return nil
	case "set":
		if len(rest) != 3 || rest[1] != "port" {
			return errors.New("uso: localtrees config set port N")
		}
		n, err := strconv.Atoi(rest[2])
		if err != nil || !validPort(n) {
			return fmt.Errorf("el puerto debe ser un número entre %d y %d", minPort, maxPort)
		}
		if err := writeSettingsPort(n); err != nil {
			return err
		}
		fmt.Printf("localtrees: puerto %d guardado en %s\n", n, settingsPath())
		if n == 80 {
			fmt.Print(privilegedPortHint)
		}
		return nil
	default:
		return fmt.Errorf("subcomando desconocido: %s", rest[0])
	}
}
