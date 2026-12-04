// Package router is the core of localtreesd: a host-based reverse proxy that
// maps a stable hostname per worktree to an ephemeral backend port.
//
// The contract that matters is that backends are addressed only by hostname.
// Ports never leave this package's route table.
package router

import (
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"sort"
	"strings"
)

// Route maps one hostname to one backend origin.
type Route struct {
	Host     string `json:"host"`
	Target   string `json:"target"`
	Project  string `json:"project"`
	Service  string `json:"service"`
	Worktree string `json:"worktree,omitempty"`
}

// Table is an immutable route table. Build it once, serve it many times.
type Table struct {
	routes  map[string]Route
	proxies map[string]*httputil.ReverseProxy
	order   []Route
}

// NewTable validates every target and compiles one reverse proxy per route.
// A bad route fails the whole table: serving a partial table hides broken
// config behind a 404 that looks like a routing bug.
func NewTable(routes []Route) (*Table, error) {
	t := &Table{
		routes:  make(map[string]Route, len(routes)),
		proxies: make(map[string]*httputil.ReverseProxy, len(routes)),
	}

	for _, r := range routes {
		host := NormalizeHost(r.Host)
		if host == "" {
			return nil, fmt.Errorf("route with empty host: %+v", r)
		}
		if _, dup := t.routes[host]; dup {
			return nil, fmt.Errorf("duplicate route for host %q", host)
		}
		target, err := url.Parse(strings.TrimSuffix(r.Target, "/"))
		if err != nil || target.Scheme == "" || target.Host == "" {
			return nil, fmt.Errorf("route %q: invalid target %q", host, r.Target)
		}

		r.Host = host
		t.routes[host] = r
		t.proxies[host] = newProxy(target, host)
		t.order = append(t.order, r)
	}

	sort.Slice(t.order, func(i, j int) bool { return t.order[i].Host < t.order[j].Host })
	return t, nil
}

func newProxy(target *url.URL, host string) *httputil.ReverseProxy {
	return &httputil.ReverseProxy{
		// -1 flushes every write immediately: dev servers stream HMR payloads
		// and SSR chunks, and buffering them makes the app feel broken.
		FlushInterval: -1,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			// Rewrite Host to the backend so Vite's allowedHosts check and
			// similar dev-server guards accept the request. The original host
			// stays available to the app as X-Forwarded-Host.
			pr.Out.Host = target.Host
			pr.SetXForwarded()
			pr.Out.Header.Set("X-Devstack-Host", host)
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			log.Printf("proxy %s -> %s: %v", host, target, err)
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusBadGateway)
			fmt.Fprintf(w, "localtrees: %s no responde (%s)\n%s\n", target, host, err)
		},
	}
}

// NormalizeHost lowercases a Host header, drops the port and the trailing dot.
func NormalizeHost(h string) string {
	h = strings.TrimSpace(h)
	if host, _, err := net.SplitHostPort(h); err == nil {
		h = host
	}
	return strings.TrimSuffix(strings.ToLower(h), ".")
}

// Lookup resolves a Host header value (port allowed) to its route.
func (t *Table) Lookup(hostport string) (Route, bool) {
	r, ok := t.routes[NormalizeHost(hostport)]
	return r, ok
}

// Routes returns the table in stable hostname order.
func (t *Table) Routes() []Route {
	out := make([]Route, len(t.order))
	copy(out, t.order)
	return out
}

// Handler serves the table. An unknown host returns 404 and lists what is
// routable, because the common failure is a typo in the hostname, not a dead
// backend.
func (t *Table) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host == "" {
			r.Host = "localhost"
		}
		route, ok := t.Lookup(r.Host)
		if !ok {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprintf(w, "localtrees: no hay ruta para %q\n\nhosts declarados:\n", r.Host)
			for _, rt := range t.order {
				fmt.Fprintf(w, "  http://%s -> %s\n", rt.Host, rt.Target)
			}
			return
		}
		t.proxies[route.Host].ServeHTTP(w, r)
	})
}
