// Command localtrees is the user-facing entrypoint for localtreesd.
//
// One static binary, no runtime dependencies. The daemon owns the route table,
// the port leases and the processes; the CLI and the MCP server are thin
// clients of its unix socket.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"localtrees/internal/client"
	"localtrees/internal/daemon"
	"localtrees/internal/proc"
	"localtrees/internal/router"
)

const version = "0.2.0-dev"

func main() {
	if err := run(os.Args[1:]); err != nil {
		var ec exitCode
		if errors.As(err, &ec) {
			os.Exit(int(ec))
		}
		fmt.Fprintf(os.Stderr, "localtrees: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		usage()
		return nil
	}
	switch args[0] {
	case "serve":
		return cmdServe(args[1:])
	case "up":
		return cmdUp(args[1:])
	case "down":
		return cmdDown(args[1:])
	case "status":
		return cmdStatus(args[1:])
	case "resolve":
		return cmdResolve(args[1:])
	case "routes":
		return cmdRoutes(args[1:])
	case "url":
		return cmdURL(args[1:])
	case "open":
		return cmdOpen(args[1:])
	case "logs":
		return cmdLogs(args[1:])
	case "task":
		return cmdTask(args[1:])
	case "tasks":
		return cmdTasks(args[1:])
	case "mcp":
		return cmdMCP(args[1:])
	case "mcp-config":
		return cmdMCPConfig()
	case "config":
		return cmdConfig(args[1:])
	case "service":
		return cmdService(args[1:])
	case "doctor":
		return cmdDoctor(args[1:])
	case "migrate-volumes":
		return cmdMigrateVolumes(args[1:])
	case "ui":
		return cmdUI(args[1:])
	case "switch", "sw":
		return cmdSwitch(args[1:])
	case "bar":
		return cmdBar(args[1:])
	case "version", "-v", "--version":
		fmt.Println("localtrees", version)
		return nil
	case "help", "-h", "--help":
		usage()
		return nil
	default:
		usage()
		return fmt.Errorf("comando desconocido: %s", args[0])
	}
}

func usage() {
	fmt.Print(`localtrees — ruteo local por hostname para worktrees en paralelo

  localtrees up       [--path DIR] [--service id]... [--wait N]
                                                       levanta el stack del worktree
  localtrees down     [--path DIR] [--all]             lo baja (--all: todos los worktrees)
  localtrees status   [--path DIR] [--json]            estado por servicio
  localtrees resolve  [--path DIR] [--json]            proyecto + worktree + URLs
  localtrees url      [--path DIR] [--service id]      la URL de esta sesión
  localtrees open     [--path DIR]                     levanta y abre el navegador
  localtrees routes   [--json]                         tabla de rutas viva
  localtrees logs     [--path DIR] [--service id] [--lines N]
  localtrees tasks    [--path DIR]                       tareas declaradas
  localtrees task     <id> [--path DIR]                  corre una tarea
  localtrees ui                                        abre el dashboard
  localtrees switch   [--list] [--print]               rota entre worktrees vivos
  localtrees bar      [--format plain|waybar|json]     salida para la barra
  localtrees mcp                                       servidor MCP por stdio
  localtrees mcp-config                                snippets para registrar el MCP
  localtrees config   [--port N] get port | set port N  puerto del proxy guardado
  localtrees service  install|uninstall|status         autoarranque de usuario (Linux/macOS)
  localtrees doctor   [--json]                         chequea config, daemon y entorno
  localtrees migrate-volumes [--from devstack] [--project ID] [--image alpine:3] [--apply]
                                                       copia volúmenes del devstack legado
  localtrees serve    [--port N] [--bind 127.0.0.1]    el daemon
  localtrees version

El dashboard vive en http://localtrees.localhost y no depende de ningún
entorno de escritorio: es la superficie visual primaria. "bar" es un
adaptador para waybar/polybar/i3blocks, no un requisito.

Cada worktree se publica como <tag>.<proyecto>.localhost y cada servicio como
<servicio>.<tag>.<proyecto>.localhost. El proxy escucha en 127.0.0.1 y en
[::1], puerto 7080 por defecto; las URLs llevan :7080 salvo que el puerto sea 80.
`)
}

// --- shared plumbing ------------------------------------------------------

type common struct {
	config       string
	port         int
	portExplicit bool
	portResolved bool
	portSource   string
	fs           *flag.FlagSet
	path         string
	json         bool
}

func addCommon(fs *flag.FlagSet, c *common) {
	c.fs = fs
	fs.StringVar(&c.config, "config", "", "directorio de configs")
	// Default 0 keeps the flag package from printing "default 80"; the real
	// default is resolved from --port, LOCALTREES_PORT and the settings file.
	fs.IntVar(&c.port, "port", 0, "puerto del proxy (default: 7080 o el configurado)")
	fs.StringVar(&c.path, "path", "", "ruta dentro del worktree (default: cwd)")
	fs.BoolVar(&c.json, "json", false, "salida JSON")
}

func (c *common) configDir() string {
	if c.config != "" {
		return c.config
	}
	if env := os.Getenv("LOCALTREES_CONFIG"); env != "" {
		return env
	}
	// DEVDATA_CONFIG is the historical override; keep honouring it so an
	// existing shell profile does not silently stop working.
	if env := os.Getenv("DEVDATA_CONFIG"); env != "" {
		return env
	}
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "localtrees"
		}
		base = filepath.Join(home, ".config")
	}
	canonical := filepath.Join(base, "localtrees")
	if _, err := os.Stat(canonical); err == nil {
		return canonical
	}
	// Read the legacy devstack directory only while the canonical one does
	// not exist. Nothing is migrated or rewritten.
	if legacy := filepath.Join(base, "devstack"); legacy != canonical {
		if _, err := os.Stat(legacy); err == nil {
			return legacy
		}
	}
	return canonical
}

func (c *common) targetPath() (string, error) {
	if c.path != "" {
		abs, err := filepath.Abs(c.path)
		if err != nil {
			return "", err
		}
		return abs, nil
	}
	return os.Getwd()
}

func runtimeDir() string {
	if base := os.Getenv("XDG_RUNTIME_DIR"); base != "" {
		return filepath.Join(base, "localtrees")
	}
	return filepath.Join(os.TempDir(), "localtrees-"+strconv.Itoa(userID()))
}

func socketPath() string { return filepath.Join(runtimeDir(), "localtreesd.sock") }

// probeSocketTimeout bounds the ownership check on an existing socket. It must
// stay short: serve is deciding whether a daemon is alive, not doing real work.
const probeSocketTimeout = 500 * time.Millisecond

// probeDaemon asks an existing socket for the daemon identity. It does not use
// client.New because that client's timeouts are tuned for real requests; the
// claim decision must fail fast and never block serve on a silent socket.
func probeDaemon(sock string) (client.Info, error) {
	var info client.Info
	dialer := &net.Dialer{Timeout: probeSocketTimeout}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", sock)
		},
	}
	defer tr.CloseIdleConnections()
	c := &http.Client{Transport: tr, Timeout: probeSocketTimeout}

	res, err := c.Get("http://unix/api/health")
	if err != nil {
		return info, err
	}
	defer res.Body.Close()
	if res.StatusCode >= 400 {
		return info, fmt.Errorf("health respondió %s", res.Status)
	}
	if err := json.NewDecoder(res.Body).Decode(&info); err != nil {
		return info, err
	}
	return info, nil
}

// claimSocket takes ownership of sock for a new serve. A socket whose daemon
// still answers belongs to a running process: refuse instead of unlinking it,
// because deleting a live socket leaves that daemon unreachable. Only a
// leftover file nobody answers on is stale and can be removed.
func claimSocket(sock string, probe func(string) (client.Info, error)) error {
	if _, err := os.Lstat(sock); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	info, err := probe(sock)
	if err == nil {
		return fmt.Errorf("ya hay un daemon escuchando en %s (pid %d); usá ese o bajalo antes", sock, info.PID)
	}
	if socketStale(err) {
		if err := os.Remove(sock); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("no pude limpiar el socket %s: %w", sock, err)
		}
		return nil
	}
	// A timeout or a malformed answer means something still holds the socket:
	// it is not stale, so serve must not steal it.
	return fmt.Errorf("el socket %s no responde pero algo contesta (%v); usá ese daemon o bajalo antes", sock, err)
}

// socketStale reports whether a failed probe proves the socket file is a
// leftover. Only a refused connection or a vanished path do; anything else
// (a timeout, a decode error) means a daemon may still be listening.
func socketStale(err error) bool {
	return errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, syscall.ENOENT) ||
		errors.Is(err, os.ErrNotExist)
}

// ensureDaemon starts `localtrees serve` detached when nobody answers, so every
// command works on a cold machine without the user managing a background job.
//
// A running daemon is reused only when it serves the same config dir and the
// same proxy port: one started with DEVDATA_CONFIG=other would otherwise
// resolve paths against the wrong projects and say nothing.
func ensureDaemon(c *common) (*client.Client, error) {
	if _, _, err := c.resolveProxyPort(); err != nil {
		return nil, err
	}

	cl := client.New(socketPath())
	bind := "127.0.0.1"
	if info, err := cl.Info(); err == nil {
		switch decideDaemon(true, info, c.configDir(), c.port, c.portExplicit) {
		case actionReuse:
			// Adopt the port the daemon already owns. With no settings file this
			// is the migration that keeps an existing :80 install on :80.
			adoptRunningPort(info, c, readSettingsPort, writeSettingsPort)
			return cl, nil
		case actionRestart:
			var warning string
			bind, warning = restartBind(info.Bind)
			if warning != "" {
				fmt.Fprintln(os.Stderr, "localtrees: "+warning)
			}
			// The old daemon may be listening somewhere else. Preserve its bind
			// across the restart only when it is loopback.
			fmt.Fprintf(os.Stderr, "localtrees: reinicio el daemon (config %s, :%d -> config %s, :%d)\n",
				info.Config, info.Port, c.configDir(), c.port)
			if info.PID > 0 {
				_ = proc.SignalProcess(info.PID, proc.Term)
			}
			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				if _, err := client.New(socketPath()).Info(); err != nil {
					break
				}
				time.Sleep(60 * time.Millisecond)
			}
		}
	}

	if err := secureDir(runtimeDir()); err != nil {
		return nil, err
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	logPath := filepath.Join(runtimeDir(), "daemon.log")
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	// Files created by older versions are 0644; tighten on the next open.
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return nil, err
	}

	cmd := exec.Command(exe, serveArgs(c.configDir(), c.port, bind)...)
	cmd.SysProcAttr = proc.DetachedAttr()
	cmd.Stdin = nil
	cmd.Stdout = f
	cmd.Stderr = f
	if err := cmd.Start(); err != nil {
		f.Close()
		return nil, fmt.Errorf("arrancar el daemon: %w", err)
	}
	f.Close()
	_ = cmd.Process.Release()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if client.New(socketPath()).Health() == nil {
			return cl, nil
		}
		time.Sleep(80 * time.Millisecond)
	}
	return nil, fmt.Errorf("el daemon no respondió; mirá %s", logPath)
}

// --- commands -------------------------------------------------------------

func cmdServe(args []string) error {
	if err := checkPlatform(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return exitCode(1)
	}
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	var c common
	addCommon(fs, &c)
	bind := fs.String("bind", "127.0.0.1", "interfaz de escucha")
	unsafeBind := fs.Bool("unsafe-bind", false, "aceptar un --bind no-loopback (expone la API de control)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := checkBind(*bind, *unsafeBind); err != nil {
		return err
	}
	if _, _, err := c.resolveProxyPort(); err != nil {
		return err
	}

	if err := secureDir(runtimeDir()); err != nil {
		return err
	}
	sock := socketPath()
	if err := checkSocketPath(sock); err != nil {
		return err
	}
	if err := claimSocket(sock, probeDaemon); err != nil {
		return err
	}

	d := daemon.New(c.configDir(), c.port, runtimeDir())
	d.SetBind(*bind)
	if err := d.Rebuild(); err != nil {
		return err
	}

	defaultBind := *bind == "127.0.0.1" || *bind == "localhost"
	proxyLns, err := listenProxy(*bind, c.port, defaultBind)
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			return fmt.Errorf("no puedo escuchar en :%d; usá el puerto por defecto 7080 (`localtrees config set port 7080`) o habilitá el 80 una vez con sysctl (ver `localtrees config set port 80`)", c.port)
		}
		return err
	}
	apiLn, err := listenUnix(sock)
	if err != nil {
		closeListeners(proxyLns)
		return fmt.Errorf("socket %s: %w", sock, err)
	}

	proxySrv := &http.Server{Handler: d.Handler(), ReadHeaderTimeout: 10 * time.Second}
	apiSrv := &http.Server{Handler: d.API(), ReadHeaderTimeout: 10 * time.Second}

	fmt.Printf("localtrees %s — proxy :%d, socket %s\n", version, c.port, sock)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, len(proxyLns)+1)
	for _, ln := range proxyLns {
		ln := ln
		go func() { errCh <- proxySrv.Serve(ln) }()
	}
	go func() { errCh <- apiSrv.Serve(apiLn) }()

	select {
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
	}

	fmt.Println("localtrees: cerrando")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = apiSrv.Shutdown(shutdownCtx)
	_ = proxySrv.Shutdown(shutdownCtx)
	_ = os.Remove(sock)
	return nil
}

func cmdUp(args []string) error {
	fs := flag.NewFlagSet("up", flag.ExitOnError)
	var c common
	addCommon(fs, &c)
	var services stringList
	fs.Var(&services, "service", "servicio a levantar (repetible)")
	// The flag package appends "(default 20)"; do not repeat it here.
	wait := fs.Int("wait", 20, "segundos a esperar el health")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cl, err := ensureDaemon(&c)
	if err != nil {
		return err
	}
	path, err := c.targetPath()
	if err != nil {
		return err
	}

	inst, err := cl.UpWait(context.Background(), path, services, time.Duration(*wait)*time.Second)
	if err != nil {
		return err
	}
	printInstance(inst)
	return nil
}

func cmdDown(args []string) error {
	fs := flag.NewFlagSet("down", flag.ExitOnError)
	var c common
	addCommon(fs, &c)
	all := fs.Bool("all", false, "bajar todos los procesos administrados, de todos los worktrees")
	if err := fs.Parse(args); err != nil {
		return err
	}
	pathSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "path" {
			pathSet = true
		}
	})
	if err := downFlagsConflict(*all, pathSet); err != nil {
		return err
	}
	cl, err := ensureDaemon(&c)
	if err != nil {
		return err
	}
	if *all {
		n, err := cl.DownAll()
		if err != nil {
			return err
		}
		fmt.Printf("localtrees: bajados %d procesos\n", n)
		return nil
	}
	path, err := c.targetPath()
	if err != nil {
		return err
	}
	notice, err := cl.Down(path)
	if err != nil {
		return err
	}
	if notice != "" {
		fmt.Fprintln(os.Stderr, "localtrees: "+notice)
	}
	fmt.Println("localtrees: bajado")
	return nil
}

// downFlagsConflict rejects --all and an explicit --path together: --all means
// every worktree, so silently ignoring a path would be a lie.
func downFlagsConflict(all, pathSet bool) error {
	if all && pathSet {
		return fmt.Errorf("--all y --path son excluyentes: --all baja todos los worktrees")
	}
	return nil
}

func cmdStatus(args []string) error {
	return statusLike("status", args, false)
}

// cmdResolve is the same view as status plus the declared task ids: it is what
// the MCP resolve tool returns.
func cmdResolve(args []string) error {
	return statusLike("resolve", args, true)
}

// statusLike resolves the instance and prints it. The --json path uses the
// compact MCP projection so both surfaces are byte-identical (P2.9).
func statusLike(name string, args []string, withTasks bool) error {
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	var c common
	addCommon(fs, &c)
	if err := fs.Parse(args); err != nil {
		return err
	}
	cl, err := ensureDaemon(&c)
	if err != nil {
		return err
	}
	path, err := c.targetPath()
	if err != nil {
		return err
	}
	inst, err := cl.Resolve(path)
	if err != nil {
		return err
	}
	if c.json {
		return printCompact(instanceView(inst, withTasks))
	}
	printInstance(inst)
	return nil
}

func cmdURL(args []string) error {
	fs := flag.NewFlagSet("url", flag.ExitOnError)
	var c common
	addCommon(fs, &c)
	service := fs.String("service", "", "servicio puntual")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cl, err := ensureDaemon(&c)
	if err != nil {
		return err
	}
	path, err := c.targetPath()
	if err != nil {
		return err
	}
	inst, err := cl.Resolve(path)
	if err != nil {
		return err
	}
	if *service == "" {
		if inst.URL == "" {
			return fmt.Errorf("%s no tiene servicios con URL; corré: localtrees up", inst.Project)
		}
		fmt.Println(inst.URL)
		return nil
	}
	for _, sv := range inst.Services {
		if sv.ID == *service {
			if sv.URL == "" {
				return fmt.Errorf("%s no está levantado; corré: localtrees up --service %s", *service, *service)
			}
			fmt.Println(sv.URL)
			return nil
		}
	}
	return fmt.Errorf("servicio %q no existe en %s", *service, inst.Project)
}

func cmdOpen(args []string) error {
	fs := flag.NewFlagSet("open", flag.ExitOnError)
	var c common
	addCommon(fs, &c)
	if err := fs.Parse(args); err != nil {
		return err
	}
	cl, err := ensureDaemon(&c)
	if err != nil {
		return err
	}
	path, err := c.targetPath()
	if err != nil {
		return err
	}
	inst, err := cl.Up(path, nil)
	if err != nil {
		return err
	}
	if inst.URL == "" {
		return fmt.Errorf("%s no expone ninguna URL", inst.Project)
	}
	fmt.Println(inst.URL)
	if err := tryOpen(inst.URL); err != nil {
		fmt.Fprintf(os.Stderr, "localtrees: abrí la URL a mano (%v)\n", err)
	}
	return nil
}

func cmdRoutes(args []string) error {
	fs := flag.NewFlagSet("routes", flag.ExitOnError)
	var c common
	addCommon(fs, &c)
	if err := fs.Parse(args); err != nil {
		return err
	}
	cl, err := ensureDaemon(&c)
	if err != nil {
		return err
	}
	if c.json {
		return printRoutesJSON(cl)
	}
	routes, err := cl.Routes()
	if err != nil {
		return err
	}
	if len(routes) == 0 {
		fmt.Println("sin rutas vivas: corré `localtrees up` en algún worktree")
		return nil
	}
	for _, r := range routes {
		fmt.Println(routeLine(r, c.port))
	}
	return nil
}

// printRoutesJSON is `routes --json`. It degrades like the MCP: a failing
// problems call keeps the route table, emits an empty problems array and warns
// on stderr instead of failing the whole view.
func printRoutesJSON(cl *client.Client) error {
	routes, err := cl.Routes()
	if err != nil {
		return err
	}
	problems, err := cl.Problems()
	if err != nil {
		fmt.Fprintf(os.Stderr, "localtrees: no pude leer los problemas del daemon (%v); sigo con la tabla de rutas\n", err)
		problems = []string{}
	}
	info, _ := cl.Info()
	return printCompact(routesEnvelope(routes, problems, info))
}

// routeLine formats one line of `localtrees routes`. The port belongs to the
// host, before the path: http://host:7080/api, never http://host/api:7080.
func routeLine(r router.Route, port int) string {
	return fmt.Sprintf("%-48s -> %s", publicURL(r.Host, port)+r.Path, r.Target)
}

func cmdLogs(args []string) error {
	fs := flag.NewFlagSet("logs", flag.ExitOnError)
	var c common
	addCommon(fs, &c)
	service := fs.String("service", "", "servicio")
	lines := fs.Int("lines", 80, "líneas")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cl, err := ensureDaemon(&c)
	if err != nil {
		return err
	}
	path, err := c.targetPath()
	if err != nil {
		return err
	}
	out, err := cl.Logs(path, *service, *lines)
	if err != nil {
		return err
	}
	fmt.Println(out)
	return nil
}

func printInstance(inst Instance) {
	label := inst.Project
	if inst.Worktree != "" {
		label += " [" + inst.Worktree + "]"
	}
	fmt.Printf("%s — %s\n", label, inst.Dir)
	for _, sv := range inst.Services {
		state := sv.State
		if sv.Port > 0 {
			state += " :" + strconv.Itoa(sv.Port)
		}
		fmt.Printf("  %-12s %-10s %s\n", sv.ID, state, sv.URL)
	}
	if inst.URL != "" {
		fmt.Printf("\n  %s\n", inst.URL)
	}
}

// Instance aliases the daemon type so printInstance stays readable.
type Instance = daemon.Instance

func encode(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// printCompact writes the same compact JSON the MCP returns, newline included.
// status, resolve and routes --json use it so an agent gets byte-identical
// output whichever surface it picks (P2.9).
func printCompact(v any) error {
	s, err := encodeCompact(v)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(os.Stdout, s)
	return err
}

func publicURL(host string, port int) string {
	if port == 80 {
		return "http://" + host
	}
	return "http://" + host + ":" + strconv.Itoa(port)
}

type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error {
	*s = append(*s, v)
	return nil
}

func cmdMCPConfig() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	fmt.Printf(`OpenCode (~/.config/opencode/opencode.json):

  "mcp": {
    "localtrees": {
      "type": "local",
      "command": [%q, "mcp"],
      "enabled": true
    }
  }

Claude Code / Codex / cualquier cliente MCP stdio:

  command: %s
  args:    ["mcp"]

Transporte: stdio, JSON-RPC 2.0. Sin red, sin puerto, sin autenticación.
El servidor arranca el daemon solo si no está corriendo.
`, exe, exe)
	return nil
}
