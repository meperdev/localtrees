// Package router is the core of localtreesd: a host-based reverse proxy that
// maps a stable hostname per worktree to an ephemeral backend port.
//
// The contract that matters is that backends are addressed only by hostname.
// Ports never leave this package's route table.
package router

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"sort"
	"strings"
)

// Route maps one hostname (and an optional path prefix) to one backend origin.
type Route struct {
	Host        string `json:"host"`
	Path        string `json:"path,omitempty"` // "" = the whole host
	StripPrefix bool   `json:"strip_prefix,omitempty"`
	Target      string `json:"target"`
	Project     string `json:"project"`
	Service     string `json:"service"`
	Worktree    string `json:"worktree,omitempty"`
}

// compiled is one route plus the reverse proxy the handler serves it with.
type compiled struct {
	route Route
	proxy *httputil.ReverseProxy
}

// hostRoutes is everything one host can serve: its path routes ordered by
// descending path length, plus the default route that catches the rest.
type hostRoutes struct {
	def   *compiled
	paths []compiled
}

// Table is an immutable route table. Build it once, serve it many times.
type Table struct {
	hosts map[string]*hostRoutes
	order []Route
}

// NewTable validates every target and compiles one reverse proxy per route.
// A bad route fails the whole table: serving a partial table hides broken
// config behind a 404 that looks like a routing bug. Two routes for the same
// host and path are rejected; the rebuild reports that as a problem first.
func NewTable(routes []Route) (*Table, error) {
	t := &Table{hosts: make(map[string]*hostRoutes, len(routes))}
	seen := make(map[string]bool, len(routes))

	for _, r := range routes {
		host := NormalizeHost(r.Host)
		if host == "" {
			return nil, fmt.Errorf("route with empty host: %+v", r)
		}
		if r.Path != "" && !strings.HasPrefix(r.Path, "/") {
			return nil, fmt.Errorf("route %q: path %q must start with /", host, r.Path)
		}
		key := host + "\x00" + r.Path
		if seen[key] {
			return nil, fmt.Errorf("duplicate route for host %q path %q", host, r.Path)
		}
		seen[key] = true
		target, err := url.Parse(strings.TrimSuffix(r.Target, "/"))
		if err != nil || target.Scheme == "" || target.Host == "" {
			return nil, fmt.Errorf("route %q: invalid target %q", host, r.Target)
		}

		r.Host = host
		c := compiled{route: r, proxy: newProxy(target, host, r.Path, r.StripPrefix)}
		hr := t.hosts[host]
		if hr == nil {
			hr = &hostRoutes{}
			t.hosts[host] = hr
		}
		if r.Path == "" {
			hr.def = &c
		} else {
			hr.paths = append(hr.paths, c)
		}
		t.order = append(t.order, r)
	}

	for _, hr := range t.hosts {
		sort.SliceStable(hr.paths, func(i, j int) bool {
			return len(hr.paths[i].route.Path) > len(hr.paths[j].route.Path)
		})
	}
	sort.Slice(t.order, func(i, j int) bool {
		if t.order[i].Host != t.order[j].Host {
			return t.order[i].Host < t.order[j].Host
		}
		return t.order[i].Path < t.order[j].Path
	})
	return t, nil
}

func isLoopbackIP(host string) bool {
	return host == "127.0.0.1" || host == "::1"
}

// dialLoopback connects to either loopback family when the target names one.
// Dev servers on modern Node bind localhost to ::1 only; the daemon publishes
// 127.0.0.1 targets, so trying the other family keeps both reachable. A
// refused IPv4 connect fails immediately, so IPv4-only servers pay nothing.
func dialLoopback(ctx context.Context, _ string, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	candidates := []string{addr}
	switch host {
	case "127.0.0.1":
		candidates = append(candidates, net.JoinHostPort("::1", port))
	case "::1":
		candidates = append(candidates, net.JoinHostPort("127.0.0.1", port))
	}
	var firstErr error
	for _, candidate := range candidates {
		conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", candidate)
		if err == nil {
			return conn, nil
		}
		if firstErr == nil {
			firstErr = err
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	return nil, firstErr
}

func newProxy(target *url.URL, host, prefix string, strip bool) *httputil.ReverseProxy {
	var transport http.RoundTripper
	if isLoopbackIP(target.Hostname()) {
		cloned := http.DefaultTransport.(*http.Transport).Clone()
		cloned.DialContext = dialLoopback
		transport = cloned
	}
	return &httputil.ReverseProxy{
		Transport: transport,
		// -1 flushes every write immediately: dev servers stream HMR payloads
		// and SSR chunks, and buffering them makes the app feel broken.
		FlushInterval: -1,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			if prefix != "" && strip {
				// The backend sees the path without the mount point, so
				// X-Forwarded-Prefix keeps the original prefix visible.
				pr.Out.Header.Set("X-Forwarded-Prefix", prefix)
				p := strings.TrimPrefix(pr.Out.URL.Path, prefix)
				if !strings.HasPrefix(p, "/") {
					p = "/" + p
				}
				pr.Out.URL.Path = p
				pr.Out.URL.RawPath = ""
			}
			// Rewrite Host to the backend so Vite's allowedHosts check and
			// similar dev-server guards accept the request. The original host
			// stays available to the app as X-Forwarded-Host.
			pr.Out.Host = target.Host
			pr.SetXForwarded()
			pr.Out.Header.Set("X-Devstack-Host", host)
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			log.Printf("proxy %s%s -> %s: %v", host, prefix, target, err)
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

// Lookup resolves a Host header value (port allowed) to its default route. A
// host that only declares path routes has no default and reports false.
func (t *Table) Lookup(hostport string) (Route, bool) {
	hr, ok := t.hosts[NormalizeHost(hostport)]
	if !ok || hr.def == nil {
		return Route{}, false
	}
	return hr.def.route, true
}

// lookup resolves a Host header and request path to the route the handler
// serves: the longest path prefix on a segment boundary, else the host default.
func (t *Table) lookup(hostport, path string) (*compiled, bool) {
	hr, ok := t.hosts[NormalizeHost(hostport)]
	if !ok {
		return nil, false
	}
	for i := range hr.paths {
		if matchPath(hr.paths[i].route.Path, path) {
			return &hr.paths[i], true
		}
	}
	if hr.def != nil {
		return hr.def, true
	}
	return nil, false
}

// matchPath reports whether prefix bounds path on a segment boundary, so /api
// matches /api, /api/ and /api/x but never /apix.
func matchPath(prefix, path string) bool {
	if prefix == "" {
		return false
	}
	return path == prefix || strings.HasPrefix(path, prefix+"/")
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
		route, ok := t.lookup(r.Host, r.URL.Path)
		if !ok {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprintf(w, "localtrees: no hay ruta para %q\n\nhosts declarados:\n", r.Host)
			for _, rt := range t.order {
				if rt.Path != "" {
					fmt.Fprintf(w, "  http://%s%s -> %s\n", rt.Host, rt.Path, rt.Target)
					continue
				}
				fmt.Fprintf(w, "  http://%s -> %s\n", rt.Host, rt.Target)
			}
			return
		}
		route.proxy.ServeHTTP(w, r)
	})
}
