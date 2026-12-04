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
	"localtrees/internal/mcp"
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

  localtrees up       [--path DIR] [--service id]...   levanta el stack del worktree
  localtrees down     [--path DIR]                     lo baja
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
  localtrees serve    [--port 80] [--bind 127.0.0.1]   el daemon
  localtrees version

El dashboard vive en http://localtrees.localhost y no depende de ningún
entorno de escritorio: es la superficie visual primaria. "bar" es un
adaptador para waybar/polybar/i3blocks, no un requisito.

Cada worktree se publica como <tag>.<proyecto>.localhost y cada servicio como
<servicio>.<tag>.<proyecto>.localhost, sin puerto en el medio.
`)
}

// --- shared plumbing ------------------------------------------------------

type common struct {
	config string
	port   int
	path   string
	json   bool
}

func addCommon(fs *flag.FlagSet, c *common) {
	fs.StringVar(&c.config, "config", "", "directorio de configs")
	fs.IntVar(&c.port, "port", 80, "puerto del proxy")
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
	return filepath.Join(os.TempDir(), "localtrees-"+strconv.Itoa(os.Getuid()))
}

func socketPath() string { return filepath.Join(runtimeDir(), "localtreesd.sock") }

// ensureDaemon starts `localtrees serve` detached when nobody answers, so every
// command works on a cold machine without the user managing a background job.
//
// A running daemon is reused only when it serves the same config dir and the
// same proxy port: one started with DEVDATA_CONFIG=other would otherwise
// resolve paths against the wrong projects and say nothing.
func ensureDaemon(c *common) (*client.Client, error) {
	cl := client.New(socketPath())
	if info, err := cl.Info(); err == nil {
		if info.Config == c.configDir() && info.Port == c.port {
			return cl, nil
		}
		fmt.Fprintf(os.Stderr, "localtrees: reinicio el daemon (config %s, :%d -> config %s, :%d)\n",
			info.Config, info.Port, c.configDir(), c.port)
		if info.PID > 0 {
			_ = syscall.Kill(info.PID, syscall.SIGTERM)
		}
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := client.New(socketPath()).Info(); err != nil {
				break
			}
			time.Sleep(60 * time.Millisecond)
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

	cmd := exec.Command(exe, "serve", "--config", c.configDir(), "--port", strconv.Itoa(c.port))
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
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

	if err := secureDir(runtimeDir()); err != nil {
		return err
	}
	sock := socketPath()
	_ = os.Remove(sock)

	d := daemon.New(c.configDir(), c.port, runtimeDir())
	if err := d.Rebuild(); err != nil {
		return err
	}

	proxyLn, err := net.Listen("tcp", net.JoinHostPort(*bind, strconv.Itoa(c.port)))
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			exe, _ := os.Executable()
			return fmt.Errorf("no puedo escuchar en :%d.\n  sudo setcap cap_net_bind_service=+ep %s\n  o usá --port 7080", c.port, exe)
		}
		return err
	}
	apiLn, err := listenUnix(sock)
	if err != nil {
		proxyLn.Close()
		return fmt.Errorf("socket %s: %w", sock, err)
	}

	proxySrv := &http.Server{Handler: d.Handler(), ReadHeaderTimeout: 10 * time.Second}
	apiSrv := &http.Server{Handler: d.API(), ReadHeaderTimeout: 10 * time.Second}

	fmt.Printf("localtrees %s — proxy :%d, socket %s\n", version, c.port, sock)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 2)
	go func() { errCh <- proxySrv.Serve(proxyLn) }()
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

	inst, err := cl.Up(path, services)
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

func cmdStatus(args []string) error {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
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
		return encode(inst)
	}
	printInstance(inst)
	return nil
}

func cmdResolve(args []string) error {
	return cmdStatus(args)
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
	routes, err := cl.Routes()
	if err != nil {
		return err
	}
	if c.json {
		return encode(routes)
	}
	if len(routes) == 0 {
		fmt.Println("sin rutas vivas: corré `localtrees up` en algún worktree")
		return nil
	}
	for _, r := range routes {
		fmt.Printf("%-48s -> %s\n", publicURL(r.Host, c.port), r.Target)
	}
	return nil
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

// --- MCP ------------------------------------------------------------------

func cmdMCP(args []string) error {
	fs := flag.NewFlagSet("mcp", flag.ExitOnError)
	var c common
	addCommon(fs, &c)
	if err := fs.Parse(args); err != nil {
		return err
	}
	srv := &mcp.Server{
		In:      os.Stdin,
		Out:     os.Stdout,
		Version: version,
		Tools:   mcpTools(),
		Call:    mcpHandler(&c),
	}
	return srv.Serve()
}

// mcpHandler resolves the daemon on every call, not once at startup: if the
// daemon died or was restarted, the next tool call brings it back instead of
// leaving the MCP connection broken for the rest of the session.
func mcpHandler(c *common) func(string, json.RawMessage) (string, error) {
	return func(name string, raw json.RawMessage) (string, error) {
		// The guide is static: it must answer even when the daemon cannot
		// start, otherwise a broken setup cannot be diagnosed from the agent.
		if name == "localtrees_guide" {
			return mcp.Guide, nil
		}

		cl, err := ensureDaemon(c)
		if err != nil {
			return "", err
		}

		var a struct {
			Path     string   `json:"path"`
			Service  string   `json:"service"`
			Services []string `json:"services"`
			Lines    int      `json:"lines"`
			ID       string   `json:"id"`
		}
		_ = json.Unmarshal(raw, &a)

		path := a.Path
		if path == "" {
			wd, err := os.Getwd()
			if err != nil {
				return "", err
			}
			path = wd
		}

		switch name {
		case "localtrees_resolve":
			inst, err := cl.Resolve(path)
			if err != nil {
				return "", err
			}
			return encodeCompact(instanceView(inst, true))

		case "localtrees_status":
			inst, err := cl.Resolve(path)
			if err != nil {
				return "", err
			}
			return encodeCompact(instanceView(inst, false))

		case "localtrees_url":
			inst, err := cl.Resolve(path)
			if err != nil {
				return "", err
			}
			if a.Service == "" {
				if inst.URL == "" {
					return "", fmt.Errorf("%s no tiene URL: corré localtrees_up", inst.Project)
				}
				return inst.URL, nil
			}
			for _, sv := range inst.Services {
				if sv.ID == a.Service {
					if sv.URL == "" {
						return "", fmt.Errorf("%s no está levantado: corré localtrees_up", a.Service)
					}
					return sv.URL, nil
				}
			}
			return "", fmt.Errorf("servicio %q no existe", a.Service)

		case "localtrees_up":
			inst, err := cl.Up(path, a.Services)
			if err != nil {
				return "", err
			}
			return encodeCompact(instanceView(inst, true))

		case "localtrees_down":
			notice, err := cl.Down(path)
			if err != nil {
				return "", err
			}
			if notice != "" {
				return "bajado. " + notice, nil
			}
			return "bajado", nil

		case "localtrees_logs":
			return cl.Logs(path, a.Service, a.Lines)

		case "localtrees_task":
			if a.ID == "" {
				return "", errors.New("falta id de tarea; localtrees_resolve las lista")
			}
			res, err := cl.Task(path, a.ID)
			if err != nil {
				return "", err
			}
			out := res.Output
			if res.Exit != 0 {
				out += fmt.Sprintf("\n[exit %d]", res.Exit)
			}
			return out, nil

		case "localtrees_routes":
			routes, err := cl.Routes()
			if err != nil {
				return "", err
			}
			return encodeCompact(routesView(routes))
		}
		return "", fmt.Errorf("tool desconocida: %s", name)
	}
}

func mcpTools() []mcp.Tool {
	pathProp := map[string]any{
		"type":        "string",
		"description": "Directorio del worktree (default: cwd de la sesión).",
	}
	schema := func(props map[string]any) map[string]any {
		all := map[string]any{"path": pathProp}
		for k, v := range props {
			all[k] = v
		}
		return map[string]any{"type": "object", "properties": all}
	}

	return []mcp.Tool{
		{
			Name:        "localtrees_guide",
			Description: "Guía completa: secuencias, config, errores y límites. No requiere el daemon.",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
		},
		{
			Name:        "localtrees_resolve",
			Description: "Proyecto, worktree, servicios y tareas del directorio actual. Usalo antes de arrancar cualquier dev server.",
			InputSchema: schema(nil),
		},
		{
			Name:        "localtrees_url",
			Description: "La URL pública del worktree actual. Es lo que se le pasa al usuario: nunca un puerto.",
			InputSchema: schema(map[string]any{"service": map[string]any{"type": "string", "description": "id (default: el principal)"}}),
		},
		{
			Name:        "localtrees_up",
			Description: "Levanta el stack del worktree actual y publica sus hostnames. Idempotente.",
			InputSchema: schema(map[string]any{"services": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "ids (default: todos)"}}),
		},
		{
			Name:        "localtrees_down",
			Description: "Baja el stack del worktree actual. Nunca toca procesos ajenos.",
			InputSchema: schema(nil),
		},
		{
			Name:        "localtrees_status",
			Description: "Estado por servicio, sin tareas: up, starting, exited, down, external.",
			InputSchema: schema(nil),
		},
		{
			Name:        "localtrees_logs",
			Description: "Últimas líneas del log de un servicio. Es el paso siguiente a un exited.",
			InputSchema: schema(map[string]any{
				"service": map[string]any{"type": "string", "description": "id del servicio"},
				"lines":   map[string]any{"type": "integer", "description": "líneas (default 80)"},
			}),
		},
		{
			Name:        "localtrees_task",
			Description: "Corre una tarea declarada (seed, migrate) levantando sus dependencias. Devuelve salida y código de salida.",
			InputSchema: schema(map[string]any{"id": map[string]any{"type": "string", "description": "id de la tarea"}}),
		},
		{
			Name:        "localtrees_routes",
			Description: "Qué hostnames responden hoy, de todos los proyectos y worktrees.",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
		},
	}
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
