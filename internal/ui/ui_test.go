package ui

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDashboardServesEmbeddedHTML(t *testing.T) {
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	srv := httptest.NewServer(Handler(api))
	defer srv.Close()

	res, err := srv.Client().Get(srv.URL + "/")
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", res.StatusCode)
	}
	if ct := res.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("content-type = %q, want text/html", ct)
	}
	if csp := res.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'none'") {
		t.Errorf("CSP missing or too permissive: %q", csp)
	}
	if cc := res.Header.Get("Cache-Control"); cc != "" {
		t.Logf("cache-control = %q", cc)
	}

	body := make([]byte, 4096)
	n, _ := res.Body.Read(body)
	if !strings.Contains(string(body[:n]), "devstack") {
		t.Error("the served page does not look like the dashboard")
	}
}

func TestUnknownPathIs404(t *testing.T) {
	srv := httptest.NewServer(Handler(http.NotFoundHandler()))
	defer srv.Close()

	res, err := srv.Client().Get(srv.URL + "/nope")
	if err != nil {
		t.Fatalf("GET /nope: %v", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", res.StatusCode)
	}
}

func TestAPIIsMounted(t *testing.T) {
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("api:" + r.URL.Path))
	})
	srv := httptest.NewServer(Handler(api))
	defer srv.Close()

	res, err := srv.Client().Get(srv.URL + "/api/instances")
	if err != nil {
		t.Fatalf("GET /api/instances: %v", err)
	}
	defer res.Body.Close()
	body := make([]byte, 128)
	n, _ := res.Body.Read(body)
	if got := string(body[:n]); got != "api:/api/instances" {
		t.Fatalf("api response = %q", got)
	}
}
