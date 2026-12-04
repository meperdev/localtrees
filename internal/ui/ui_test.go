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
	srv := httptest.NewServer(Handler(api, "127.0.0.1"))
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
	srv := httptest.NewServer(Handler(api, "127.0.0.1"))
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
	srv := httptest.NewServer(Handler(http.NotFoundHandler(), "127.0.0.1"))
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
	srv := httptest.NewServer(Handler(api, "127.0.0.1"))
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

// testDashboardHost mirrors the daemon hostname; ui cannot import daemon.
const testDashboardHost = "localtrees.localhost"

// recordingAPI counts forwarded requests so the guard tests can prove that a
// refused request never reaches the daemon API.
type recordingAPI struct {
	calls int
}

func (a *recordingAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.calls++
	w.WriteHeader(http.StatusOK)
}

func TestMutationWithoutOriginIsRefused(t *testing.T) {
	api := &recordingAPI{}
	h := Handler(api, testDashboardHost)

	req := httptest.NewRequest(http.MethodPost, "http://"+testDashboardHost+"/api/up", strings.NewReader("{}"))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
	if got := strings.TrimSpace(rec.Body.String()); got != "cross-origin request refused" {
		t.Errorf("body = %q, want %q", got, "cross-origin request refused")
	}
	if api.calls != 0 {
		t.Fatalf("stub API reached %d times, want 0", api.calls)
	}
}

func TestMutationFromForeignOriginIsRefused(t *testing.T) {
	api := &recordingAPI{}
	h := Handler(api, testDashboardHost)

	req := httptest.NewRequest(http.MethodPost, "http://"+testDashboardHost+"/api/up", strings.NewReader("{}"))
	req.Header.Set("Origin", "http://evil.example")
	req.Header.Set("X-LocalTrees-CSRF", "1")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
	if api.calls != 0 {
		t.Fatalf("stub API reached %d times, want 0", api.calls)
	}
}

func TestMutationWithoutCSRFHeaderIsRefused(t *testing.T) {
	api := &recordingAPI{}
	h := Handler(api, testDashboardHost)

	req := httptest.NewRequest(http.MethodPost, "http://"+testDashboardHost+"/api/up", strings.NewReader("{}"))
	req.Header.Set("Origin", "http://"+testDashboardHost)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
	if api.calls != 0 {
		t.Fatalf("stub API reached %d times, want 0", api.calls)
	}
}

func TestSameOriginMutationPasses(t *testing.T) {
	api := &recordingAPI{}
	h := Handler(api, testDashboardHost)

	req := httptest.NewRequest(http.MethodPost, "http://"+testDashboardHost+":7080/api/up", strings.NewReader("{}"))
	req.Header.Set("Origin", "http://"+testDashboardHost+":7080")
	req.Header.Set("X-LocalTrees-CSRF", "1")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %q)", rec.Code, rec.Body.String())
	}
	if api.calls != 1 {
		t.Fatalf("stub API reached %d times, want 1", api.calls)
	}
}

func TestForeignHostIsRefused(t *testing.T) {
	api := &recordingAPI{}
	h := Handler(api, testDashboardHost)

	req := httptest.NewRequest(http.MethodGet, "http://evil.example/api/instances", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
	if api.calls != 0 {
		t.Fatalf("stub API reached %d times, want 0", api.calls)
	}
}

func TestReadOnlyRequestPasses(t *testing.T) {
	api := &recordingAPI{}
	h := Handler(api, testDashboardHost)

	req := httptest.NewRequest(http.MethodGet, "http://"+testDashboardHost+"/api/instances", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if api.calls != 1 {
		t.Fatalf("stub API reached %d times, want 1", api.calls)
	}
}

func TestDashboardSendsCSRFHeader(t *testing.T) {
	if !strings.Contains(string(index), "X-LocalTrees-CSRF") {
		t.Fatal("index.html does not send the X-LocalTrees-CSRF header on mutations")
	}
}
