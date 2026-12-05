package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"

	"localtrees/internal/client"
	"localtrees/internal/daemon"
	"localtrees/internal/router"
)

// P2.9: the CLI --json projection must be byte-for-byte what the MCP returns
// for the same daemon state. These tests drive both real surfaces against one
// fake unix-socket daemon.

// startParityDaemon serves an HTTP daemon at the isolated socketPath, so the
// CLI commands (which resolve that path) and the injected MCP handler talk to
// the same process. The socket dir is short to stay below sun_path.
func startParityDaemon(t *testing.T, handler http.Handler) *client.Client {
	t.Helper()
	dir, err := os.MkdirTemp("", "lt")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	t.Setenv("XDG_RUNTIME_DIR", dir)
	t.Setenv("LOCALTREES_PORT", "7080")
	if err := os.MkdirAll(runtimeDir(), 0o700); err != nil {
		t.Fatalf("mkdir runtime: %v", err)
	}
	sock := socketPath()
	if len(sock) >= 104 {
		t.Fatalf("socket path is %d bytes, want < 104: %s", len(sock), sock)
	}
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	srv := &http.Server{Handler: handler}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = ln.Close()
	})
	return client.New(sock)
}

// parityHandler serves the four endpoints the CLI and MCP touch. problemsFail
// simulates a daemon that answers routes but not problems.
func parityHandler(t *testing.T, inst daemon.Instance, routes []router.Route, problems []string, problemsFail bool) http.Handler {
	t.Helper()
	instRaw, err := json.Marshal(inst)
	if err != nil {
		t.Fatalf("marshal instance: %v", err)
	}
	routesRaw, err := json.Marshal(routes)
	if err != nil {
		t.Fatalf("marshal routes: %v", err)
	}
	problemsRaw, err := json.Marshal(problems)
	if err != nil {
		t.Fatalf("marshal problems: %v", err)
	}
	cfg := os.Getenv("LOCALTREES_CONFIG")
	mux := http.NewServeMux()
	mux.HandleFunc("/api/health", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok": true, "config": cfg, "port": 7080, "bind": "127.0.0.1",
			"pid": 4321, "started_at": "2026-12-04T10:00:00Z",
		})
	})
	mux.HandleFunc("/api/resolve", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(instRaw)
	})
	mux.HandleFunc("/api/routes", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(routesRaw)
	})
	mux.HandleFunc("/api/problems", func(w http.ResponseWriter, r *http.Request) {
		if problemsFail {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		_, _ = w.Write(problemsRaw)
	})
	return mux
}

// runBoth runs the MCP tool and the CLI command and returns their JSON.
func runBoth(t *testing.T, cl *client.Client, tool string, cli func() error) (string, string) {
	t.Helper()
	h := &mcpHandler{ensure: func() (*client.Client, error) { return cl, nil }}
	res := h.handle(context.Background(), tool, map[string]any{})
	if res.IsError {
		t.Fatalf("%s MCP call failed: %s", tool, res.Text)
	}
	var cliErr error
	out := captureStdout(t, func() { cliErr = cli() })
	if cliErr != nil {
		t.Fatalf("%s CLI call failed: %v", tool, cliErr)
	}
	return out, res.Text
}

func TestJSONParityStatusRealSurfaces(t *testing.T) {
	cl := startParityDaemon(t, parityHandler(t, sample(), nil, nil, false))
	cli, mcp := runBoth(t, cl, "localtrees_status", func() error { return cmdStatus([]string{"--json"}) })
	if cli != mcp+"\n" {
		t.Fatalf("status CLI JSON differs from the MCP projection:\ncli: %q\nmcp: %q", cli, mcp)
	}
}

func TestJSONParityResolveRealSurfaces(t *testing.T) {
	cl := startParityDaemon(t, parityHandler(t, sample(), nil, nil, false))
	cli, mcp := runBoth(t, cl, "localtrees_resolve", func() error { return cmdResolve([]string{"--json"}) })
	if cli != mcp+"\n" {
		t.Fatalf("resolve CLI JSON differs from the MCP projection:\ncli: %q\nmcp: %q", cli, mcp)
	}
}

func TestJSONParityRoutesRealSurfaces(t *testing.T) {
	routes := []router.Route{
		{Host: "web.p.localhost", Project: "p", Service: "web", Worktree: "main", Target: "http://127.0.0.1:3003"},
		{Host: "web.p.localhost", Path: "/api", Project: "p", Service: "api", Worktree: "main", Target: "http://127.0.0.1:3004"},
	}
	cl := startParityDaemon(t, parityHandler(t, sample(), routes, []string{"one problem"}, false))
	cli, mcp := runBoth(t, cl, "localtrees_routes", func() error { return cmdRoutes([]string{"--json"}) })
	if cli != mcp+"\n" {
		t.Fatalf("routes CLI JSON differs from the MCP projection:\ncli: %q\nmcp: %q", cli, mcp)
	}
}

// routes --json degrades like the MCP: a failing problems call keeps the route
// table, prints an empty problems array and warns on stderr.
func TestRoutesJSONDegradesWhenProblemsFail(t *testing.T) {
	cl := startParityDaemon(t, parityHandler(t, sample(), []router.Route{
		{Host: "api.p.localhost", Project: "p", Service: "api", Target: "http://127.0.0.1:3004"},
	}, nil, true))
	_ = cl
	stdout, stderr := captureBoth(t, func() {
		if err := cmdRoutes([]string{"--json"}); err != nil {
			t.Errorf("routes failed when only problems is down: %v", err)
		}
	})
	var body struct {
		Routes   []map[string]any `json:"routes"`
		Problems []string         `json:"problems"`
	}
	if err := json.Unmarshal([]byte(stdout), &body); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, stdout)
	}
	if len(body.Routes) != 1 {
		t.Errorf("routes = %v, want the live table", body.Routes)
	}
	if body.Problems == nil || len(body.Problems) != 0 {
		t.Errorf("problems = %v, want an empty array", body.Problems)
	}
	if !strings.Contains(stderr, "problemas") {
		t.Errorf("stderr does not warn about the problems failure: %q", stderr)
	}
}

// The envelope always carries an array: an agent must never have to special
// case a null problems field.
func TestRoutesEnvelopeProblemsNeverNull(t *testing.T) {
	raw, err := json.Marshal(routesEnvelope(nil, nil, client.Info{}))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !strings.Contains(string(raw), `"problems":[]`) {
		t.Fatalf("problems is not an empty array: %s", raw)
	}
}

// The human path did not change when --json moved to the MCP projection: it
// still prints the project/worktree line and one line per service.
func TestStatusHumanOutputUnchanged(t *testing.T) {
	out := captureStdout(t, func() {
		printInstance(sample())
	})
	for _, want := range []string{
		"meperpos [fix-login] — /tmp/meperpos",
		"web",
		"http://web.fix-login.meperpos.localhost",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("human status lost %q:\n%s", want, out)
		}
	}
}

// captureBoth captures stdout and stderr for a call that writes to both.
func captureBoth(t *testing.T, fn func()) (string, string) {
	t.Helper()
	oldOut, oldErr := os.Stdout, os.Stderr
	rOut, wOut, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe stdout: %v", err)
	}
	rErr, wErr, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe stderr: %v", err)
	}
	os.Stdout, os.Stderr = wOut, wErr
	defer func() { os.Stdout, os.Stderr = oldOut, oldErr }()
	fn()
	_ = wOut.Close()
	_ = wErr.Close()
	out, _ := io.ReadAll(rOut)
	errOut, _ := io.ReadAll(rErr)
	_ = rOut.Close()
	_ = rErr.Close()
	return string(out), string(errOut)
}
