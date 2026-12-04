// Package ui serves the localtrees dashboard: one embedded HTML file, no CDN,
// no build step, no fonts to fetch. It is the visual surface that does not
// depend on any desktop environment.
package ui

import (
	_ "embed"
	"net"
	"net/http"
	"net/url"
	"strings"
)

//go:embed index.html
var index []byte

// Handler serves the dashboard at / and the daemon API under /api/.
//
// The dashboard is bound to a TCP port, so the API mounted here is reachable
// from any page the browser loads. dashboardHost is the only host allowed to
// use it, and mutations must also prove a same-origin request. The
// unix-socket API used by the CLI is not affected: it is protected by socket
// permissions instead.
func Handler(api http.Handler, dashboardHost string) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		// No external origins at all: the panel is local-only by construction.
		h.Set("Content-Security-Policy",
			"default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; img-src data:; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		_, _ = w.Write(index)
	})

	mux.Handle("/api/", guardAPI(api, dashboardHost))
	return mux
}

// guardAPI rejects requests aimed at another host (DNS rebinding) and mutations
// that do not come from the dashboard origin. Reads stay open so the panel can
// render without extra headers.
func guardAPI(api http.Handler, dashboardHost string) http.Handler {
	host := normalizeHost(dashboardHost)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if normalizeHost(r.Host) != host {
			http.Error(w, "cross-origin request refused", http.StatusForbidden)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && !sameOrigin(r, host) {
			http.Error(w, "cross-origin request refused", http.StatusForbidden)
			return
		}
		api.ServeHTTP(w, r)
	})
}

// sameOrigin requires an Origin matching dashboardHost on the same port and the
// custom CSRF header. A custom header forces a CORS preflight, which this
// server never answers, so a cross-site page cannot send it.
func sameOrigin(r *http.Request, dashboardHost string) bool {
	if r.Header.Get("X-LocalTrees-CSRF") != "1" {
		return false
	}
	raw := r.Header.Get("Origin")
	if raw == "" {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.Host == "" {
		return false
	}
	if normalizeHost(u.Host) != dashboardHost {
		return false
	}
	return splitHostPort(u.Host) == splitHostPort(r.Host)
}

// normalizeHost lowercases a Host value and strips the port, IPv6 brackets and
// a trailing dot, so equivalent spellings compare equal.
func normalizeHost(h string) string {
	h = strings.ToLower(strings.TrimSpace(h))
	if host, _, err := net.SplitHostPort(h); err == nil {
		h = host
	}
	h = strings.TrimPrefix(h, "[")
	h = strings.TrimSuffix(h, "]")
	return strings.TrimSuffix(h, ".")
}

// splitHostPort returns the port of a Host value, or "" when it has none.
func splitHostPort(h string) string {
	_, port, err := net.SplitHostPort(strings.TrimSpace(h))
	if err != nil {
		return ""
	}
	return port
}
