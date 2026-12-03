// Command devstack is the user-facing entrypoint for devstackd.
//
// It is one static binary with no runtime dependencies: no bash, no jq, no
// node. The daemon owns the route table and the proxy; the CLI only reads it.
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
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"devstack/internal/config"
	"devstack/internal/plan"
	"devstack/internal/router"
)

const version = "0.1.0-dev"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "devstack: %v\n", err)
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
	case "routes":
		return cmdRoutes(args[1:])
	case "version", "-v", "--version":
		fmt.Println("devstack", version)
		return nil
	case "help", "-h", "--help":
		usage()
		return nil
	default:
		if strings.HasPrefix(args[0], "-") {
			usage()
			return fmt.Errorf("comando desconocido: %s", args[0])
		}
		usage()
		return fmt.Errorf("comando desconocido: %s", args[0])
	}
}

func usage() {
	fmt.Print(`devstack — ruteo local por hostname para worktrees en paralelo

  devstack serve   [--bind 127.0.0.1] [--port 7080] [--config DIR]
                   [--project ID] [--worktree TAG]
  devstack routes  [--config DIR] [--project ID] [--worktree TAG] [--json]
  devstack version

Cada proyecto declarado en <config>/<id>.json queda publicado como
http://<id>.localhost:<port> y cada servicio como
http://<servicio>.<id>.localhost:<port>. Con --worktree TAG el tag entra
delante del proyecto: http://<tag>.<id>.localhost:<port>.

Variables: DEVDATA_CONFIG (directorio de configs)
`)
}

// configDir resolves the config directory: flag, then DEVDATA_CONFIG, then the
// same default the bash CLI uses.
func configDir(flagValue string) string {
	if flagValue != "" {
		return flagValue
	}
	if env := os.Getenv("DEVDATA_CONFIG"); env != "" {
		return env
	}
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "devstack"
		}
		base = filepath.Join(home, ".config")
	}
	return filepath.Join(base, "devstack")
}

func loadTable(configFlag, project, worktree string) (*router.Table, *config.Store, error) {
	dir := configDir(configFlag)
	store, problems, err := config.LoadDir(dir)
	if err != nil {
		return nil, nil, err
	}
	for _, p := range problems {
		fmt.Fprintf(os.Stderr, "devstack: aviso: %v\n", p)
	}

	selected, err := store.Selected(project)
	if err != nil {
		return nil, store, err
	}

	table, err := router.NewTable(plan.Build(selected, worktree))
	if err != nil {
		return nil, store, err
	}
	return table, store, nil
}

func cmdRoutes(args []string) error {
	fs := flag.NewFlagSet("routes", flag.ExitOnError)
	configFlag := fs.String("config", "", "directorio de configs")
	project := fs.String("project", "", "solo este proyecto")
	worktree := fs.String("worktree", "", "tag de worktree")
	asJSON := fs.Bool("json", false, "salida JSON")
	port := fs.Int("port", 7080, "puerto que se usa al imprimir las URLs")
	if err := fs.Parse(args); err != nil {
		return err
	}

	table, _, err := loadTable(*configFlag, *project, *worktree)
	if err != nil {
		return err
	}

	if *asJSON {
		type routeOut struct {
			router.Route
			URL string `json:"url"`
		}
		out := make([]routeOut, 0)
		for _, r := range table.Routes() {
			out = append(out, routeOut{Route: r, URL: publicURL(r.Host, *port)})
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(out)
	}

	if len(table.Routes()) == 0 {
		fmt.Println("sin rutas: ningún proyecto declara un servicio con url o puerto")
		return nil
	}
	for _, r := range table.Routes() {
		fmt.Printf("%-44s -> %s\n", publicURL(r.Host, *port), r.Target)
	}
	return nil
}

func cmdServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	configFlag := fs.String("config", "", "directorio de configs")
	project := fs.String("project", "", "solo este proyecto")
	worktree := fs.String("worktree", "", "tag de worktree")
	bind := fs.String("bind", "127.0.0.1", "interfaz de escucha")
	port := fs.Int("port", 7080, "puerto del proxy")
	if err := fs.Parse(args); err != nil {
		return err
	}

	table, _, err := loadTable(*configFlag, *project, *worktree)
	if err != nil {
		return err
	}
	if len(table.Routes()) == 0 {
		return errors.New("sin rutas: ningún proyecto declara un servicio con url o puerto")
	}

	addr := net.JoinHostPort(*bind, strconv.Itoa(*port))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("no puedo escuchar en %s: %w", addr, err)
	}

	printBanner(table.Routes(), *port)

	srv := &http.Server{
		Handler:           table.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(ln) }()

	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		fmt.Println("\ndevstack: cerrando")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	}
}

func printBanner(routes []router.Route, port int) {
	fmt.Printf("devstack %s — proxy en :%d\n\n", version, port)
	for _, r := range routes {
		fmt.Printf("  %-46s -> %s\n", publicURL(r.Host, port), r.Target)
	}
	fmt.Println("\nCtrl+C para cerrar")
}

func publicURL(host string, port int) string {
	if port == 80 {
		return "http://" + host
	}
	return "http://" + net.JoinHostPort(host, strconv.Itoa(port))
}
