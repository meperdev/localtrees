// Package plan turns declared projects into a route table. It is the only
// place that decides how a hostname is shaped, so the CLI, the daemon and the
// MCP server cannot disagree.
package plan

import (
	"net"
	"strconv"
	"strings"

	"devstack/internal/config"
	"devstack/internal/router"
)

// Build derives one route per project plus one per declared service.
//
//	<project>.localhost              -> the service marked open (or the first)
//	<service>.<project>.localhost    -> that service
//
// A worktree tag, when set, goes in front of the project:
//
//	<worktree>.<project>.localhost   -> main service of that worktree
//	<service>.<worktree>.<project>.localhost
func Build(projects []config.Project, worktree string) []router.Route {
	var out []router.Route

	for _, p := range projects {
		main, ok := mainService(p)
		if !ok {
			continue
		}

		root := router.Host(worktree, p.ID)
		out = append(out, router.Route{
			Host:     root,
			Target:   target(main),
			Project:  p.ID,
			Service:  main.ID,
			Worktree: worktree,
		})

		for _, s := range p.Services {
			if s.ID == "" {
				continue
			}
			if target(s) == "" {
				continue
			}
			out = append(out, router.Route{
				Host:     router.Host(s.ID, worktree, p.ID),
				Target:   target(s),
				Project:  p.ID,
				Service:  s.ID,
				Worktree: worktree,
			})
		}
	}

	return out
}

// mainService picks the service the bare project hostname should point at:
// the one flagged "open" (the CLI opens it in the browser), else the first one
// with an address.
func mainService(p config.Project) (config.Service, bool) {
	for _, s := range p.Services {
		if s.Open && target(s) != "" {
			return s, true
		}
	}
	for _, s := range p.Services {
		if target(s) != "" {
			return s, true
		}
	}
	return config.Service{}, false
}

// target resolves the backend origin for a service, preferring the declared
// url and falling back to the loopback port.
func target(s config.Service) string {
	if u := strings.TrimRight(strings.TrimSpace(s.URL), "/"); u != "" {
		if !strings.Contains(u, "://") {
			return "http://" + u
		}
		return u
	}
	if s.Port > 0 {
		return "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(s.Port))
	}
	return ""
}
