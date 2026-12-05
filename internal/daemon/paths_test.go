package daemon

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// pathBackend answers with its name and the path it saw, so a test can tell
// which service received the request and whether the prefix was rewritten.
func pathBackend(t *testing.T, name string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Backend", name)
		w.Header().Set("X-Saw-Path", r.URL.Path)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func getWithHost(t *testing.T, srv *httptest.Server, host, path string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, srv.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = host
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("GET %s%s: %v", host, path, err)
	}
	t.Cleanup(func() { res.Body.Close() })
	return res
}

// newPathRouteDaemon writes one project whose open `web` service routes /api
// to `api`, both backed by external URLs so no process is started.
func newPathRouteDaemon(t *testing.T) *Daemon {
	t.Helper()
	web := pathBackend(t, "web")
	api := pathBackend(t, "api")

	proj := t.TempDir()
	cfg := t.TempDir()
	body := fmt.Sprintf(`{"name":"P","dir":%q,"services":[
		{"id":"web","url":%q,"open":true,"routes":[{"path":"/api","service":"api"}]},
		{"id":"api","url":%q}]}`, proj, web.URL, api.URL)
	if err := os.WriteFile(filepath.Join(cfg, "p.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	d := New(cfg, 7080, t.TempDir())
	t.Cleanup(d.Close)
	if err := d.Rebuild(); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	return d
}

func TestPathRouteReachesTheTargetService(t *testing.T) {
	d := newPathRouteDaemon(t)
	srv := httptest.NewServer(d.Handler())
	defer srv.Close()

	res := getWithHost(t, srv, "web.p.localhost", "/api/ping")
	if got := res.Header.Get("X-Backend"); got != "api" {
		t.Fatalf("/api/ping on the web host reached %q, want api: %v", got, d.Problems())
	}
	if got := res.Header.Get("X-Saw-Path"); got != "/api/ping" {
		t.Errorf("path = %q, want /api/ping (no strip by default)", got)
	}

	res = getWithHost(t, srv, "web.p.localhost", "/")
	if got := res.Header.Get("X-Backend"); got != "web" {
		t.Fatalf("/ on the web host reached %q, want web", got)
	}
}

func TestRootHostGetsPathRoutes(t *testing.T) {
	d := newPathRouteDaemon(t)
	srv := httptest.NewServer(d.Handler())
	defer srv.Close()

	res := getWithHost(t, srv, "p.localhost", "/api/ping")
	if got := res.Header.Get("X-Backend"); got != "api" {
		t.Fatalf("root host /api reached %q, want api: %v", got, d.Problems())
	}
}

// A path route whose target service is down must be reported: falling through
// silently hides a declared route that will never work.
func TestPathRouteTargetDownIsAProblem(t *testing.T) {
	web := pathBackend(t, "web")
	proj := t.TempDir()
	cfg := t.TempDir()
	body := fmt.Sprintf(`{"name":"P","dir":%q,"services":[
		{"id":"web","url":%q,"open":true,"routes":[{"path":"/api","service":"api"}]},
		{"id":"api"}]}`, proj, web.URL)
	if err := os.WriteFile(filepath.Join(cfg, "p.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	d := New(cfg, 7080, t.TempDir())
	t.Cleanup(d.Close)
	if err := d.Rebuild(); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}

	const want = "path web.p.localhost/api → api is not running"
	for _, problem := range d.Problems() {
		if strings.Contains(problem, want) {
			return
		}
	}
	t.Fatalf("Problems() did not report %q: %v", want, d.Problems())
}

// Two services that slug to the same host and declare the same path: the first
// route wins and the second is reported, never silently dropped.
func TestPathRouteConflictIsAProblem(t *testing.T) {
	web := pathBackend(t, "web")
	api := pathBackend(t, "api")

	proj := t.TempDir()
	cfg := t.TempDir()
	body := fmt.Sprintf(`{"name":"P","dir":%q,"services":[
		{"id":"owner_1","url":%q,"routes":[{"path":"/api","service":"api"}]},
		{"id":"owner-1","url":%q,"routes":[{"path":"/api","service":"api"}]},
		{"id":"api","url":%q}]}`, proj, web.URL, web.URL, api.URL)
	if err := os.WriteFile(filepath.Join(cfg, "p.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	d := New(cfg, 7080, t.TempDir())
	t.Cleanup(d.Close)
	if err := d.Rebuild(); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}

	var found bool
	for _, problem := range d.Problems() {
		if strings.Contains(problem, "/api") && strings.Contains(problem, "claimed") {
			found = true
		}
	}
	if !found {
		t.Fatalf("Problems() did not report the path conflict: %v", d.Problems())
	}
}
