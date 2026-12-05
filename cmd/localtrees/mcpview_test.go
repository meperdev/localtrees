package main

import (
	"encoding/json"
	"strings"
	"testing"

	"localtrees/internal/client"
	"localtrees/internal/daemon"
	"localtrees/internal/router"
)

func sample() daemon.Instance {
	return daemon.Instance{
		Project:  "meperpos",
		Name:     "MeperPOS",
		Worktree: "fix-login",
		Branch:   "fix/login",
		Dir:      "/tmp/meperpos",
		Repo:     "/tmp/meperpos",
		URL:      "http://fix-login.meperpos.localhost",
		Services: []daemon.ServiceView{
			{ID: "db", Label: "postgres", Managed: true, Port: 5434, State: "up"},
			{ID: "api", Label: "backend", Managed: true, Port: 3004, State: "exited"},
			{ID: "web", Label: "frontend", Managed: true, Port: 3003, State: "up",
				URL: "http://web.fix-login.meperpos.localhost", Open: true},
		},
		Tasks: []daemon.TaskView{
			{ID: "seed", Label: "Datos de prueba", Cmd: "npm run seed", Needs: []string{"db"}},
			{ID: "migrate", Label: "Migraciones", Cmd: "npm run migrate:dev", Needs: []string{"db"}},
		},
	}
}

func TestInstanceViewDropsNoise(t *testing.T) {
	got := instanceView(sample(), true)

	if got.Project != "meperpos" || got.Worktree != "fix-login" {
		t.Fatalf("identity lost: %+v", got)
	}
	if len(got.Services) != 3 {
		t.Fatalf("services = %d, want 3", len(got.Services))
	}
	if got.Services[1].ID != "api" || got.Services[1].State != "exited" {
		t.Errorf("service state lost: %+v", got.Services[1])
	}
	if got.Services[1].URL != "" {
		t.Errorf("dead service should not carry a URL: %+v", got.Services[1])
	}
	if got.Services[2].URL == "" {
		t.Error("live service lost its URL")
	}
	if len(got.Tasks) != 2 || got.Tasks[0] != "seed" {
		t.Errorf("tasks = %v, want ids only", got.Tasks)
	}

	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	for _, banned := range []string{"target", "managed", "label", "port", "repo", "branch"} {
		if strings.Contains(string(raw), `"`+banned+`"`) {
			t.Errorf("projection still carries %q: %s", banned, raw)
		}
	}
}

// The retry hint only appears when the daemon set it.
func TestInstanceViewCarriesRetryAfter(t *testing.T) {
	inst := sample()
	inst.RetryAfterMS = 2000
	raw, err := json.Marshal(instanceView(inst, true))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"retry_after_ms":2000`) {
		t.Errorf("projection lost retry_after_ms: %s", raw)
	}

	inst.RetryAfterMS = 0
	raw, err = json.Marshal(instanceView(inst, true))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "retry_after_ms") {
		t.Errorf("projection carries an empty retry_after_ms: %s", raw)
	}
}

func TestStatusViewOmitsTasks(t *testing.T) {
	got := instanceView(sample(), false)
	if got.Tasks != nil {
		t.Errorf("status should not carry tasks: %v", got.Tasks)
	}
}

func TestRoutesViewDropsTarget(t *testing.T) {
	got := routesView([]router.Route{{
		Host: "api.meperpos.localhost", Target: "http://127.0.0.1:3004",
		Project: "meperpos", Service: "api",
	}})
	raw, _ := json.Marshal(got)
	if strings.Contains(string(raw), "127.0.0.1") || strings.Contains(string(raw), "target") {
		t.Fatalf("route view leaks the backend target: %s", raw)
	}
	if !strings.Contains(string(raw), "api.meperpos.localhost") {
		t.Fatalf("route view lost the host: %s", raw)
	}
}

func TestProjectionIsMuchSmallerThanTheDaemonStruct(t *testing.T) {
	full, _ := json.MarshalIndent(sample(), "", "  ")
	lean, _ := encodeCompact(instanceView(sample(), true))
	if len(lean) >= len(full)/2 {
		t.Fatalf("projection not small enough: %d vs %d", len(lean), len(full))
	}
}

// A path route keeps its path; the host default omits the field entirely.
func TestRoutesViewCarriesPathOnlyWhenSet(t *testing.T) {
	got := routesView([]router.Route{
		{Host: "web.acme.localhost", Project: "acme", Service: "web"},
		{Host: "web.acme.localhost", Path: "/api", Project: "acme", Service: "api"},
	})
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(raw), `"path"`) != 1 {
		t.Fatalf("path appears %d times, want once: %s", strings.Count(string(raw), `"path"`), raw)
	}
	if !strings.Contains(string(raw), `"path":"/api"`) {
		t.Fatalf("route view lost the path: %s", raw)
	}
}

// The routes envelope is the global view, so it carries the daemon identity an
// agent needs to notice that URLs belong to an older daemon.
func TestDaemonViewCarriesIdentity(t *testing.T) {
	raw, err := json.Marshal(daemonView(client.Info{
		PID:       4321,
		Port:      7080,
		StartedAt: "2026-12-04T10:00:00Z",
	}))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got["pid"] != float64(4321) {
		t.Errorf("pid = %v, want 4321", got["pid"])
	}
	if got["port"] != float64(7080) {
		t.Errorf("port = %v, want 7080", got["port"])
	}
	if got["started_at"] != "2026-12-04T10:00:00Z" {
		t.Errorf("started_at = %v, want the RFC3339 start time", got["started_at"])
	}
	if len(got) != 3 {
		t.Errorf("daemon view has %d keys, want exactly pid, port, started_at: %s", len(got), raw)
	}
}
