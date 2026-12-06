package main

import (
	"fmt"
	"testing"

	"localtrees/internal/router"
)

// The port belongs to the host, before the path. Regression: the line used to
// build host+path first, yielding http://web.p.localhost/api:7080.
func TestRouteLinePutsPortBeforePath(t *testing.T) {
	cases := []struct {
		name  string
		route router.Route
		port  int
		url   string
	}{
		{
			name:  "path with a non-80 port",
			route: router.Route{Host: "web.p.localhost", Path: "/api", Target: "http://127.0.0.1:3000"},
			port:  7080,
			url:   "http://web.p.localhost:7080/api",
		},
		{
			name:  "path on port 80",
			route: router.Route{Host: "web.p.localhost", Path: "/api", Target: "http://127.0.0.1:3000"},
			port:  80,
			url:   "http://web.p.localhost/api",
		},
		{
			name:  "no path is unchanged",
			route: router.Route{Host: "web.p.localhost", Target: "http://127.0.0.1:3000"},
			port:  7080,
			url:   "http://web.p.localhost:7080",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			want := fmt.Sprintf("%-48s -> %s", tc.url, tc.route.Target)
			if got := routeLine(tc.route, tc.port); got != want {
				t.Fatalf("routeLine = %q, want %q", got, want)
			}
		})
	}
}
