package daemon

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// Regression: the proxy used to capture the route table at construction time,
// so every route added later returned 404 while the API happily reported it.
func TestHandlerSeesRoutesBuiltAfterConstruction(t *testing.T) {
	cfg := t.TempDir()
	err := os.WriteFile(filepath.Join(cfg, "p.json"), []byte(`{
		"name": "P",
		"dir": "/tmp/p",
		"services": [{"id": "web", "url": "http://127.0.0.1:1", "open": true}]
	}`), 0o644)
	if err != nil {
		t.Fatal(err)
	}

	d := New(cfg, 80, t.TempDir())
	handler := d.Handler() // obtained before any route existed

	if err := d.Rebuild(); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}

	srv := httptest.NewServer(handler)
	defer srv.Close()

	req, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
	req.Host = "p.localhost"

	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	defer res.Body.Close()

	// The backend is dead on purpose: 502 proves the route exists. 404 would
	// mean the handler never saw the rebuilt table.
	if res.StatusCode == http.StatusNotFound {
		t.Fatal("handler returned 404 for a route built after construction")
	}
	if res.StatusCode != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", res.StatusCode)
	}
}

func TestResolveRejectsUnknownPath(t *testing.T) {
	cfg := t.TempDir()
	d := New(cfg, 80, t.TempDir())
	if _, err := d.Resolve(t.TempDir()); err == nil {
		t.Fatal("expected an error for a path outside every declared project")
	}
}
