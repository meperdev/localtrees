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
func cmdDoctor(args []string) error { return runDoctorCmd(args, newDoctorEnv) }

// runDoctorCmd is the testable command boundary: makeEnv injects the whole
// environment so a test never reads the real paths, socket or resolver.
func runDoctorCmd(args []string, makeEnv func(*common, int, string) doctorEnv) error {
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
	checks := runDoctor(makeEnv(&c, port, c.portSource))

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
	daemon, running, info := checkDaemon(env)
	return []doctorCheck{
		checkConfig(env),
		checkRuntime(env),
		daemon,
		checkPort(env, running, info),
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

	_, err := env.lstat(env.runtimeDir)
	switch {
	case err != nil && os.IsNotExist(err):
		warn = fmt.Sprintf("%s no existe todavía; se crea al arrancar el daemon", env.runtimeDir)
	case err != nil:
		issues = append(issues, fmt.Sprintf("no pude leer %s: %v", env.runtimeDir, err))
	default:
		if problem, _ := runtimeDirProblem(env.runtimeDir, env.lstat); problem != "" {
			issues = append(issues, problem)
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

func checkDaemon(env doctorEnv) (doctorCheck, bool, client.Info) {
	c := doctorCheck{Check: "daemon"}
	info, err := env.info()
	if err != nil {
		c.Status = doctorWarn
		c.Detail = fmt.Sprintf("no responde en %s", env.socketPath)
		c.Next = "localtrees up"
		return c, false, client.Info{}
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
	return c, true, info
}

func checkPort(env doctorEnv, daemonRunning bool, info client.Info) doctorCheck {
	c := doctorCheck{Check: "port"}
	source := env.portSource
	if source == "" {
		source = "default"
	}
	if daemonRunning {
		if info.Port > 0 && info.Port != env.port {
			c.Status = doctorWarn
			c.Detail = fmt.Sprintf("el daemon corre en :%d pero el puerto configurado es :%d; reinicialo para aplicar", info.Port, env.port)
			return c
		}
		c.Status = doctorOK
		c.Detail = fmt.Sprintf("puerto %d (fuente: %s); el daemon lo ocupa", env.port, source)
		return c
	}

	// No daemon: probe both loopback families, because the daemon listens on
	// both. The first busy family is the one to name; an unavailable IPv6 stack
	// is skipped instead of reported as a failure.
	if fail, _ := probePortFamily(env, "tcp4", "127.0.0.1", "IPv4"); fail != nil {
		return *fail
	}
	if fail, skip := probePortFamily(env, "tcp6", "::1", "IPv6"); fail != nil && !skip {
		return *fail
	}
	c.Status = doctorOK
	c.Detail = fmt.Sprintf("puerto %d libre (fuente: %s)", env.port, source)
	return c
}

// probePortFamily opens one loopback family's port and closes it immediately.
// It returns a failing check for a busy or unopenable port, and skip=true when
// the family does not exist on this host (EAFNOSUPPORT/EADDRNOTAVAIL).
func probePortFamily(env doctorEnv, network, host, family string) (fail *doctorCheck, skip bool) {
	addr := net.JoinHostPort(host, strconv.Itoa(env.port))
	ln, err := env.listen(network, addr)
	if err == nil {
		_ = ln.Close()
		return nil, false
	}
	if network == "tcp6" && (errors.Is(err, syscall.EAFNOSUPPORT) || errors.Is(err, syscall.EADDRNOTAVAIL)) {
		return nil, true
	}
	c := doctorCheck{Check: "port"}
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
		c.Detail = fmt.Sprintf("el puerto %d ya está en uso en %s", env.port, family)
		c.Next = "elegí otro puerto con localtrees config set port N"
	default:
		c.Status = doctorFail
		c.Detail = fmt.Sprintf("no pude abrir %s: %v", addr, err)
	}
	return &c, false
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
