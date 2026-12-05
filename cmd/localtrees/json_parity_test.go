package main

import (
	"encoding/json"
	"strings"
	"testing"

	"localtrees/internal/client"
	"localtrees/internal/router"
)

// P2.9: the CLI --json projection must be byte-for-byte what the MCP returns
// for the same input, so an agent can choose either surface. These tests feed
// the shared builders through both encoders and compare the exact bytes.

func TestJSONParityStatus(t *testing.T) {
	inst := sample()
	cli := captureStdout(t, func() {
		if err := printCompact(instanceView(inst, false)); err != nil {
			t.Fatalf("status encoder: %v", err)
		}
	})
	want := jsonResult(instanceView(inst, false)).Text + "\n"
	if cli != want {
		t.Fatalf("status CLI JSON differs from the MCP projection:\ncli: %q\nmcp: %q", cli, want)
	}
}

func TestJSONParityResolve(t *testing.T) {
	inst := sample()
	cli := captureStdout(t, func() {
		if err := printCompact(instanceView(inst, true)); err != nil {
			t.Fatalf("resolve encoder: %v", err)
		}
	})
	want := jsonResult(instanceView(inst, true)).Text + "\n"
	if cli != want {
		t.Fatalf("resolve CLI JSON differs from the MCP projection:\ncli: %q\nmcp: %q", cli, want)
	}
}

func TestJSONParityRoutes(t *testing.T) {
	routes := []router.Route{
		{Host: "web.p.localhost", Project: "p", Service: "web", Worktree: "main", Target: "http://127.0.0.1:3003"},
		{Host: "web.p.localhost", Path: "/api", Project: "p", Service: "api", Worktree: "main", Target: "http://127.0.0.1:3004"},
	}
	problems := []string{"path web.p.localhost/api → api is not running"}
	info := client.Info{PID: 4321, Port: 7080, StartedAt: "2026-12-04T10:00:00Z"}

	cli := captureStdout(t, func() {
		if err := printCompact(routesEnvelope(routes, problems, info)); err != nil {
			t.Fatalf("routes encoder: %v", err)
		}
	})
	want := jsonResult(routesEnvelope(routes, problems, info)).Text + "\n"
	if cli != want {
		t.Fatalf("routes CLI JSON differs from the MCP projection:\ncli: %q\nmcp: %q", cli, want)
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
