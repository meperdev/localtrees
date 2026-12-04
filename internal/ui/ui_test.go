package ui

import (
	"io"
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

	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	page := string(body)
	for _, want := range []string{"LocalTrees", "localtrees.localhost", `class="mark"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the served page is missing %q", want)
		}
	}
}

func TestDashboardCSPAllowsDataFavicon(t *testing.T) {
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	srv := httptest.NewServer(Handler(api))
	defer srv.Close()

	res, err := srv.Client().Get(srv.URL + "/")
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	defer res.Body.Close()

	if csp := res.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "img-src data:") {
		t.Errorf("CSP must allow data: images for the favicon, got: %q", csp)
	}
	body, _ := io.ReadAll(res.Body)
	if !strings.Contains(string(body), `rel="icon" href="data:image/svg+xml`) {
		t.Errorf("dashboard favicon missing or not a data: URI")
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
