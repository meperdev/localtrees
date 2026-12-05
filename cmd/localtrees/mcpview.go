package main

import (
	"encoding/json"

	"localtrees/internal/client"
	"localtrees/internal/daemon"
	"localtrees/internal/router"
)

// The MCP pays for every byte on every call, so agents get a projection of the
// daemon state, not the daemon's own structs. Only fields that change a
// decision survive: an agent never needs the repo path twice, the service
// label, the backend target, or the port it is forbidden to mention.
type mcpInstance struct {
	Project      string       `json:"project"`
	Worktree     string       `json:"worktree,omitempty"`
	URL          string       `json:"url,omitempty"`
	Services     []mcpService `json:"services"`
	Tasks        []string     `json:"tasks,omitempty"`
	RetryAfterMS int          `json:"retry_after_ms,omitempty"`
}

type mcpService struct {
	ID    string `json:"id"`
	State string `json:"state"`
	URL   string `json:"url,omitempty"`
}

type mcpRoute struct {
	Host     string `json:"host"`
	Path     string `json:"path,omitempty"`
	Project  string `json:"project"`
	Service  string `json:"service"`
	Worktree string `json:"worktree,omitempty"`
}

// instanceView projects an instance. Tasks are ids only: the agent does not
// schedule needs, localtrees does, and three task objects cost four times as
// much as three strings.
func instanceView(inst daemon.Instance, withTasks bool) mcpInstance {
	out := mcpInstance{
		Project:      inst.Project,
		Worktree:     inst.Worktree,
		URL:          inst.URL,
		RetryAfterMS: inst.RetryAfterMS,
	}
	for _, s := range inst.Services {
		out.Services = append(out.Services, mcpService{ID: s.ID, State: s.State, URL: s.URL})
	}
	if withTasks {
		for _, t := range inst.Tasks {
			out.Tasks = append(out.Tasks, t.ID)
		}
	}
	return out
}

// mcpDaemon is the identity of the daemon that owns the route table. The
// global view carries it so an agent can notice URLs from a previous process.
type mcpDaemon struct {
	PID       int    `json:"pid"`
	Port      int    `json:"port"`
	StartedAt string `json:"started_at"`
}

func daemonView(info client.Info) mcpDaemon {
	return mcpDaemon{PID: info.PID, Port: info.Port, StartedAt: info.StartedAt}
}

// routesView drops the backend target: it is the internal address the agent
// must never use.
func routesView(routes []router.Route) []mcpRoute {
	out := make([]mcpRoute, 0, len(routes))
	for _, r := range routes {
		out = append(out, mcpRoute{
			Host:     r.Host,
			Path:     r.Path,
			Project:  r.Project,
			Service:  r.Service,
			Worktree: r.Worktree,
		})
	}
	return out
}

// routesResponse is the global envelope: the live table, the rebuild problems
// and the daemon identity. Both the MCP tool and `routes --json` return exactly
// this, so an agent sees the same bytes on either surface.
type routesResponse struct {
	Routes   []mcpRoute `json:"routes"`
	Problems []string   `json:"problems"`
	Daemon   mcpDaemon  `json:"daemon"`
}

// routesEnvelope builds the shared routes projection. Problems is always an
// array: an agent must never have to special case a null field.
func routesEnvelope(routes []router.Route, problems []string, info client.Info) routesResponse {
	if problems == nil {
		problems = []string{}
	}
	return routesResponse{
		Routes:   routesView(routes),
		Problems: problems,
		Daemon:   daemonView(info),
	}
}

// encodeCompact is the only JSON the MCP should emit. Indentation is pure cost
// when the reader is a model.
func encodeCompact(v any) (string, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}
