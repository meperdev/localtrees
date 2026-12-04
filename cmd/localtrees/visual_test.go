package main

import (
	"encoding/json"
	"strings"
	"testing"

	"localtrees/internal/daemon"
)

func inst(project, worktree, url string, states ...string) daemon.Instance {
	src := daemon.Instance{Project: project, Worktree: worktree, URL: url, Dir: "/tmp/" + project}
	for i, st := range states {
		src.Services = append(src.Services, daemon.ServiceView{
			ID:    "s" + string(rune('a'+i)),
			URL:   "http://svc.localhost",
			State: st,
		})
	}
	return src
}

func TestSwitchChoicesSkipsInstancesWithoutURL(t *testing.T) {
	lines, urls := switchChoices([]daemon.Instance{
		inst("meperpos", "", "http://meperpos.localhost", "up"),
		inst("meperpos", "fix-login", "http://fix-login.meperpos.localhost", "up", "down"),
		inst("wcmanager", "", "", "down"),
	})

	if len(lines) != 2 || len(urls) != 2 {
		t.Fatalf("got %d lines / %d urls, want 2/2: %v", len(lines), len(urls), lines)
	}
	if urls[0] != "http://meperpos.localhost" || urls[1] != "http://fix-login.meperpos.localhost" {
		t.Fatalf("urls out of order: %v", urls)
	}
	if !strings.Contains(lines[0], "main") {
		t.Errorf("base worktree not labelled main: %q", lines[0])
	}
	if !strings.Contains(lines[1], "1/2") {
		t.Errorf("state summary missing or wrong: %q", lines[1])
	}
}

func TestBarPayload(t *testing.T) {
	instances := []daemon.Instance{
		inst("p", "", "http://p.localhost", "up"),
		inst("p", "fix", "http://fix.p.localhost", "down"),
	}

	plain, err := barPayload(instances, "plain")
	if err != nil {
		t.Fatal(err)
	}
	if plain != "dev 1/2" {
		t.Errorf("plain = %q, want dev 1/2", plain)
	}

	raw, err := barPayload(instances, "waybar")
	if err != nil {
		t.Fatal(err)
	}
	var out barOut
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("waybar output is not JSON: %v (%s)", err, raw)
	}
	if out.Text != "dev 1" {
		t.Errorf("text = %q, want dev 1", out.Text)
	}
	if out.Class != "partial" {
		t.Errorf("class = %q, want partial", out.Class)
	}
	if !strings.Contains(out.Tooltip, "p/fix") {
		t.Errorf("tooltip lost the worktree: %q", out.Tooltip)
	}

	if _, err := barPayload(instances, "nope"); err == nil {
		t.Error("unknown format should fail")
	}
}

func TestBarClassEdges(t *testing.T) {
	none, _ := barPayload(nil, "waybar")
	var out barOut
	_ = json.Unmarshal([]byte(none), &out)
	if out.Class != "down" {
		t.Errorf("empty class = %q, want down", out.Class)
	}

	all, _ := barPayload([]daemon.Instance{inst("p", "", "http://p.localhost", "up", "up")}, "waybar")
	_ = json.Unmarshal([]byte(all), &out)
	if out.Class != "up" || out.Text != "dev 2" {
		t.Errorf("all-up = %+v, want class up / text dev 2", out)
	}
}
