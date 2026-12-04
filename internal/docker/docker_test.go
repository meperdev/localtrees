package docker

import (
	"encoding/json"
	"testing"
)

func decodeJSON(s string) (map[string]any, error) {
	var raw map[string]any
	err := json.Unmarshal([]byte(s), &raw)
	return raw, err
}

// fixture is the shape `docker compose config --format json` emits for the
// real MeperPOS postgres compose, including the explicit container_name and
// the loopback host_ip that localtrees must keep.
const fixture = `{
  "name": "backend",
  "services": {
    "postgres": {
      "image": "postgres:15-alpine",
      "container_name": "postgres-db",
      "ports": [
        {"mode": "ingress", "target": 5432, "published": "5432", "protocol": "tcp", "host_ip": "127.0.0.1"}
      ],
      "volumes": [
        {"type": "volume", "source": "postgres_data", "target": "/var/lib/postgresql/data"}
      ]
    }
  },
  "volumes": {"postgres_data": {"name": "backend_postgres_data"}},
  "networks": {"default": {"name": "backend_default"}}
}`

func decode(t *testing.T) map[string]any {
	t.Helper()
	raw, err := decodeJSON(fixture)
	if err != nil {
		t.Fatalf("decode fixture: %v", err)
	}
	return raw
}

func TestIsolateRewritesIdentityAndPort(t *testing.T) {
	raw := decode(t)

	got, selected, err := Isolate(raw, "localtrees-meperpos", "postgres-db", 5434)
	if err != nil {
		t.Fatalf("Isolate: %v", err)
	}
	if selected != "postgres" {
		t.Fatalf("selected = %q, want postgres", selected)
	}
	if got["name"] != "localtrees-meperpos" {
		t.Errorf("name = %v, want localtrees-meperpos", got["name"])
	}

	svc := got["services"].(map[string]any)["postgres"].(map[string]any)
	if _, ok := svc["container_name"]; ok {
		t.Error("container_name survived: two projects would fight over the name")
	}

	port := svc["ports"].([]any)[0].(map[string]any)
	if port["published"] != "5434" {
		t.Errorf("published = %v, want 5434", port["published"])
	}
	if port["host_ip"] != "127.0.0.1" {
		t.Errorf("host_ip = %v, want the loopback bind preserved", port["host_ip"])
	}
	if port["target"] != float64(5432) {
		t.Errorf("target = %v, want 5432 untouched", port["target"])
	}

	vol := got["volumes"].(map[string]any)["postgres_data"].(map[string]any)
	if vol["name"] != "localtrees-meperpos_postgres_data" {
		t.Errorf("volume name = %v, want it namespaced", vol["name"])
	}
	net := got["networks"].(map[string]any)["default"].(map[string]any)
	if net["name"] != "localtrees-meperpos_default" {
		t.Errorf("network name = %v, want it namespaced", net["name"])
	}
}

func TestIsolateKeepsExternalResources(t *testing.T) {
	raw, err := decodeJSON(`{
	  "services": {"db": {"image": "x"}},
	  "volumes": {"shared": {"external": true, "name": "shared"}},
	  "networks": {"shared": {"external": true}}
	}`)
	if err != nil {
		t.Fatal(err)
	}

	got, _, err := Isolate(raw, "localtrees-p", "", 0)
	if err != nil {
		t.Fatalf("Isolate: %v", err)
	}
	vol := got["volumes"].(map[string]any)["shared"].(map[string]any)
	if vol["name"] != "shared" {
		t.Errorf("external volume was renamed: %v", vol["name"])
	}
	net := got["networks"].(map[string]any)["shared"].(map[string]any)
	if name, ok := net["name"]; ok && name != "shared" {
		t.Errorf("external network was renamed: %v", name)
	}
}

func TestIsolateRejectsAmbiguousCompose(t *testing.T) {
	raw, err := decodeJSON(`{"services": {"a": {"image": "x"}, "b": {"image": "y"}}}`)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := Isolate(raw, "localtrees-p", "", 0); err == nil {
		t.Fatal("expected an error for a multi-service compose without 'container'")
	}
}

func TestIsolateRejectsUnknownContainer(t *testing.T) {
	raw := decode(t)
	if _, _, err := Isolate(raw, "localtrees-p", "nope", 0); err == nil {
		t.Fatal("expected an error for a container that is not in the compose")
	}
}

func TestComposeProjectName(t *testing.T) {
	cases := map[string]string{
		"meperpos":       "localtrees-meperpos",
		"MeperPOS":       "localtrees-meperpos",
		"meperpos-loans": "localtrees-meperpos-loans",
		"weird id":       "localtrees-weird-id",
		"":               "localtrees-project",
	}
	for in, want := range cases {
		if got := ComposeProjectName(in); got != want {
			t.Errorf("ComposeProjectName(%q) = %q, want %q", in, got, want)
		}
	}
}
