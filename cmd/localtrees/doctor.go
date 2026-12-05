package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"localtrees/internal/client"
	"localtrees/internal/config"
)

// Doctor reports the state of the local environment without starting or
// restarting anything. It only reads the daemon's identity from the socket;
// every check is a pure function over an injected environment so tests never
// touch the real paths, socket, resolver or docker.
const (
	doctorOK   = "ok"
	doctorWarn = "warn"
	doctorFail = "fail"
)

type doctorCheck struct {
	Check  string `json:"check"`
	Status string `json:"status"`
	Detail string `json:"detail"`
	Next   string `json:"next,omitempty"`
}

type doctorEnv struct {
	goos        string
	configDir   string
	runtimeDir  string
	socketPath  string
	servicePath string
	port        int
	portSource  string

	info     func() (client.Info, error)
	listen   func(network, addr string) (net.Listener, error)
	dial     func(network, addr string, timeout time.Duration) error
	lookup   func(host string) ([]string, error)
	readFile func(path string) ([]byte, error)
	stat     func(path string) (os.FileInfo, error)
	lstat    func(path string) (os.FileInfo, error)
	load     func(dir string) (*config.Store, []error, error)
	docker   func() bool
}

// cmdDoctor prints one Spanish line per check, or the JSON array with --json.
// It exits 1 when any check fails, so a script can gate on it.
func cmdDoctor(args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ExitOnError)
	var c common
	addCommon(fs, &c)
	if err := fs.Parse(args); err != nil {
		return err
	}
	port, _, err := c.resolveProxyPort()
	if err != nil {
		return err
	}
	checks := runDoctor(newDoctorEnv(&c, port, doctorPortSource(&c)))

	if c.json {
		if err := encode(checks); err != nil {
			return err
		}
	} else {
		printDoctor(checks)
	}
	if doctorFailed(checks) {
		return exitCode(1)
	}
	return nil
}

// doctorPortSource names where the effective port came from, for display only.
// It mirrors resolvePort's precedence without repeating its diagnostics.
func doctorPortSource(c *common) string {
	flagSet := false
	if c.fs != nil {
		c.fs.Visit(func(f *flag.Flag) {
			if f.Name == "port" {
				flagSet = true
			}
		})
	}
	if flagSet {
		return "flag"
	}
	if raw := os.Getenv("LOCALTREES_PORT"); raw != "" {
		if n, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil && validPort(n) {
			return "env"
		}
	}
	if _, ok := readSettingsPort(); ok {
		return "settings"
	}
	return "default"
}

func newDoctorEnv(c *common, port int, source string) doctorEnv {
	goos := runtime.GOOS
	home, _ := os.UserHomeDir()
	servicePath := ""
	switch goos {
	case "linux":
		servicePath = systemdUserUnitPath(os.Getenv("XDG_CONFIG_HOME"), home)
	case "darwin":
		servicePath = launchAgentPath(home)
	}
	cl := client.New(socketPath())
	return doctorEnv{
		goos:        goos,
		configDir:   c.configDir(),
		runtimeDir:  runtimeDir(),
		socketPath:  socketPath(),
		servicePath: servicePath,
		port:        port,
		portSource:  source,
		info:        cl.Info,
		listen:      net.Listen,
		dial: func(network, addr string, timeout time.Duration) error {
			conn, err := net.DialTimeout(network, addr, timeout)
			if err != nil {
				return err
			}
			return conn.Close()
		},
		lookup: func(host string) ([]string, error) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			return net.DefaultResolver.LookupHost(ctx, host)
		},
		readFile: os.ReadFile,
		stat:     os.Stat,
		lstat:    os.Lstat,
		load:     config.LoadDir,
		docker: func() bool {
			_, err := exec.LookPath("docker")
			return err == nil
		},
	}
}

func runDoctor(env doctorEnv) []doctorCheck {
	daemon, running := checkDaemon(env)
	return []doctorCheck{
		checkConfig(env),
		checkRuntime(env),
		daemon,
		checkPort(env, running),
		checkLocalhost(env),
		checkDocker(env),
		doctorPlatform(env),
		checkService(env),
	}
}

func doctorFailed(checks []doctorCheck) bool {
	for _, c := range checks {
		if c.Status == doctorFail {
			return true
		}
	}
	return false
}

func doctorMark(status string) string {
	switch status {
	case doctorWarn:
		return "!"
	case doctorFail:
		return "✗"
	default:
		return "✓"
	}
}

func printDoctor(checks []doctorCheck) {
	for _, c := range checks {
		fmt.Printf("%s %-8s %s\n", doctorMark(c.Status), c.Check, c.Detail)
		if c.Next != "" {
			fmt.Printf("  next: %s\n", c.Next)
		}
	}
}

func checkConfig(env doctorEnv) doctorCheck {
	c := doctorCheck{Check: "config"}
	fi, err := env.stat(env.configDir)
	if err != nil {
		c.Status = doctorFail
		if os.IsNotExist(err) {
			c.Detail = fmt.Sprintf("no existe %s", env.configDir)
			c.Next = "creá el directorio y un <proyecto>.json"
		} else {
			c.Detail = fmt.Sprintf("no pude leer %s: %v", env.configDir, err)
		}
		return c
	}
	if !fi.IsDir() {
		c.Status = doctorFail
		c.Detail = fmt.Sprintf("%s no es un directorio", env.configDir)
		return c
	}
	store, problems, err := env.load(env.configDir)
	if err != nil {
		c.Status = doctorFail
		c.Detail = err.Error()
		return c
	}
	count := 0
	if store != nil {
		count = len(store.IDs())
	}
	switch {
	case len(problems) > 0:
		c.Status = doctorWarn
		c.Detail = fmt.Sprintf("%d proyectos, %d problemas: %s", count, len(problems), joinProblems(problems))
		c.Next = "corregí los problemas listados"
	case count == 0:
		c.Status = doctorWarn
		c.Detail = fmt.Sprintf("0 proyectos en %s", env.configDir)
		c.Next = "agregá un <proyecto>.json"
	default:
		c.Status = doctorOK
		c.Detail = fmt.Sprintf("%d proyectos en %s", count, env.configDir)
	}
	return c
}

func joinProblems(problems []error) string {
	parts := make([]string, 0, len(problems))
	for _, p := range problems {
		parts = append(parts, p.Error())
	}
	return strings.Join(parts, "; ")
}

func checkRuntime(env doctorEnv) doctorCheck {
	c := doctorCheck{Check: "runtime"}
	var issues []string
	warn := ""

	fi, err := env.lstat(env.runtimeDir)
	switch {
	case err != nil && os.IsNotExist(err):
		warn = fmt.Sprintf("%s no existe todavía; se crea al arrancar el daemon", env.runtimeDir)
	case err != nil:
		issues = append(issues, fmt.Sprintf("no pude leer %s: %v", env.runtimeDir, err))
	default:
		if err := inspectRuntimeDir(env.runtimeDir, fi); err != nil {
			issues = append(issues, err.Error())
		}
	}
	if err := checkSocketPath(env.socketPath); err != nil {
		issues = append(issues, err.Error())
	}

	switch {
	case len(issues) > 0:
		c.Status = doctorFail
		c.Detail = strings.Join(issues, "; ")
		c.Next = "corregí los permisos o acortá la ruta del socket (TMPDIR/XDG_RUNTIME_DIR)"
	case warn != "":
		c.Status = doctorWarn
		c.Detail = warn
		c.Next = "localtrees up"
	default:
		c.Status = doctorOK
		c.Detail = fmt.Sprintf("%s (0700), socket %s (%d bytes)", env.runtimeDir, env.socketPath, len(env.socketPath))
	}
	return c
}

// inspectRuntimeDir repeats secureDir's checks without changing anything: a
// symlink, a foreign owner or a group/world-accessible mode is a failure the
// user has to fix. Ownership comes from the platform-specific fileOwner.
func inspectRuntimeDir(path string, fi os.FileInfo) error {
	if fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s es un symlink; secureDir lo rechaza", path)
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s no es un directorio", path)
	}
	if uid, ok := fileOwner(fi); ok {
		if self := os.Getuid(); self >= 0 && uid != self {
			return fmt.Errorf("%s pertenece a uid %d, no a %d", path, uid, self)
		}
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%s tiene permisos %04o; no debe ser accesible por grupo u otros (secureDir lo deja en 0700)", path, fi.Mode().Perm())
	}
	return nil
}

func checkDaemon(env doctorEnv) (doctorCheck, bool) {
	c := doctorCheck{Check: "daemon"}
	info, err := env.info()
	if err != nil {
		c.Status = doctorWarn
		c.Detail = fmt.Sprintf("no responde en %s", env.socketPath)
		c.Next = "localtrees up"
		return c, false
	}
	started := info.StartedAt
	if started == "" {
		started = "desconocido"
	}
	c.Status = doctorOK
	c.Detail = fmt.Sprintf("pid %d, puerto %d, bind %s, arrancado %s", info.PID, info.Port, info.Bind, started)
	if info.Port > 0 {
		addr := net.JoinHostPort("::1", strconv.Itoa(info.Port))
		if err := env.dial("tcp6", addr, 300*time.Millisecond); err != nil {
			c.Status = doctorWarn
			c.Detail += "; el daemon no escucha en ::1; reinicialo para que tome el listener IPv6"
		}
	}
	return c, true
}

func checkPort(env doctorEnv, daemonRunning bool) doctorCheck {
	c := doctorCheck{Check: "port"}
	source := env.portSource
	if source == "" {
		source = "default"
	}
	if daemonRunning {
		c.Status = doctorOK
		c.Detail = fmt.Sprintf("puerto %d (fuente: %s); el daemon lo ocupa", env.port, source)
		return c
	}

	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(env.port))
	ln, err := env.listen("tcp4", addr)
	if err == nil {
		_ = ln.Close()
		c.Status = doctorOK
		c.Detail = fmt.Sprintf("puerto %d libre (fuente: %s)", env.port, source)
		return c
	}

	switch {
	case errors.Is(err, os.ErrPermission):
		c.Status = doctorFail
		c.Detail = fmt.Sprintf("permiso denegado al abrir %s", addr)
		if env.goos == "linux" {
			if raw, rerr := env.readFile("/proc/sys/net/ipv4/ip_unprivileged_port_start"); rerr == nil {
				c.Detail += fmt.Sprintf("; ip_unprivileged_port_start=%s", strings.TrimSpace(string(raw)))
			}
			c.Detail += fmt.Sprintf("; habilitá el puerto una vez con: sudo sysctl -w net.ipv4.ip_unprivileged_port_start=%d", env.port)
		}
		c.Next = "corré el comando sysctl (solo lo imprime doctor) y volvé a probar"
	case errors.Is(err, syscall.EADDRINUSE):
		c.Status = doctorFail
		c.Detail = fmt.Sprintf("el puerto %d ya está en uso", env.port)
		c.Next = "elegí otro puerto con localtrees config set port N"
	default:
		c.Status = doctorFail
		c.Detail = fmt.Sprintf("no pude abrir %s: %v", addr, err)
	}
	return c
}

func checkLocalhost(env doctorEnv) doctorCheck {
	const host = "doctor.localtrees.localhost"
	c := doctorCheck{Check: "localhost"}
	addrs, err := env.lookup(host)
	if err == nil && len(addrs) > 0 {
		c.Status = doctorOK
		c.Detail = fmt.Sprintf("%s resuelve a %s", host, strings.Join(addrs, ", "))
		return c
	}
	c.Status = doctorWarn
	c.Detail = fmt.Sprintf("no pude resolver %s; si el cliente no resuelve *.localhost, pedí http://127.0.0.1:%d/ con el header Host", host, env.port)
	c.Next = fmt.Sprintf("curl -H 'Host: %s' http://127.0.0.1:%d/", host, env.port)
	return c
}

func checkDocker(env doctorEnv) doctorCheck {
	c := doctorCheck{Check: "docker"}
	if env.docker() {
		c.Status = doctorOK
		c.Detail = "docker disponible en PATH"
		return c
	}
	c.Status = doctorWarn
	c.Detail = "docker no está en PATH; los servicios con compose no van a arrancar"
	c.Next = "instalá Docker o Docker Desktop"
	return c
}

func doctorPlatform(env doctorEnv) doctorCheck {
	c := doctorCheck{Check: "platform"}
	switch env.goos {
	case "linux":
		if raw, err := env.readFile("/proc/version"); err == nil && strings.Contains(strings.ToLower(string(raw)), "microsoft") {
			c.Status = doctorOK
			c.Detail = "Linux en WSL2; los navegadores de Windows llegan por el reenvío de localhost de WSL y el puerto debe estar libre del lado de Windows"
		} else {
			c.Status = doctorOK
			c.Detail = "Linux"
		}
	case "darwin":
		c.Status = doctorOK
		c.Detail = "macOS"
	default:
		c.Status = doctorFail
		c.Detail = fmt.Sprintf("%s no está soportado de forma nativa; usá WSL2", env.goos)
		c.Next = "instalá localtrees dentro de WSL2 (ver README)"
	}
	return c
}

func checkService(env doctorEnv) doctorCheck {
	c := doctorCheck{Check: "service"}
	if env.servicePath == "" {
		c.Status = doctorWarn
		c.Detail = "autoarranque no disponible en este SO"
		return c
	}
	if _, err := env.stat(env.servicePath); err == nil {
		c.Status = doctorOK
		c.Detail = fmt.Sprintf("archivo de autoarranque presente en %s (solo presencia: no verifica que systemd o launchd lo tenga cargado)", env.servicePath)
		return c
	} else if !os.IsNotExist(err) {
		c.Status = doctorFail
		c.Detail = fmt.Sprintf("no pude leer %s: %v", env.servicePath, err)
		return c
	}
	c.Status = doctorWarn
	c.Detail = fmt.Sprintf("no hay archivo de autoarranque en %s (solo se reporta presencia de archivo); el daemon no sobrevive el reinicio", env.servicePath)
	c.Next = "localtrees service install"
	return c
}
