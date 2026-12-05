package mcp

import sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

// Effect is the declared side effect of a tool. Annotations are derived from
// it once here so a new tool cannot ship with an inconsistent hint set.
type Effect string

const (
	EffectRead  Effect = "read"
	EffectStart Effect = "start"
	EffectStop  Effect = "stop"
	EffectRun   Effect = "run"
)

// Shared defaults for the logs and task budgets. The schemas and the handler
// both use these so an omitted value cannot drift from what is advertised.
const (
	DefaultLogLines      = 80
	DefaultMaxBytes      = 8192
	DefaultWaitSeconds   = 30
	DefaultUpWaitSeconds = 20
	MaxWaitSeconds       = 55
)

// ToolDef is one advertised tool. It is the single source of truth for the
// name, title, description, input schema and effect.
type ToolDef struct {
	Name        string
	Title       string
	Description string
	Effect      Effect
	Schema      map[string]any
}

// annotations derives the four MCP hints plus the display title from Effect.
func (t ToolDef) annotations() *sdkmcp.ToolAnnotations {
	a := &sdkmcp.ToolAnnotations{Title: t.Title}
	f := false
	switch t.Effect {
	case EffectRead:
		a.ReadOnlyHint = true
		a.DestructiveHint = &f
		a.IdempotentHint = true
		a.OpenWorldHint = &f
	case EffectStart:
		a.ReadOnlyHint = false
		a.DestructiveHint = &f
		a.IdempotentHint = true
		a.OpenWorldHint = &f
	case EffectStop:
		trueVal := true
		a.ReadOnlyHint = false
		a.DestructiveHint = &trueVal
		a.IdempotentHint = true
		a.OpenWorldHint = &f
	case EffectRun:
		trueVal := true
		a.ReadOnlyHint = false
		a.DestructiveHint = &trueVal
		a.IdempotentHint = false
		a.OpenWorldHint = &f
	}
	return a
}

func (t ToolDef) sdkTool() *sdkmcp.Tool {
	return &sdkmcp.Tool{
		Name:        t.Name,
		Title:       t.Title,
		Description: t.Description,
		InputSchema: t.Schema,
		Annotations: t.annotations(),
	}
}

func object(props map[string]any) map[string]any {
	return map[string]any{
		"type":                 "object",
		"properties":           props,
		"additionalProperties": false,
	}
}

func strProp(description string) map[string]any {
	return map[string]any{"type": "string", "description": description}
}

func toolDefs() []ToolDef {
	path := strProp("Worktree dir. Default: cwd.")
	service := strProp("Service id.")
	services := map[string]any{
		"type":        "array",
		"items":       map[string]any{"type": "string"},
		"uniqueItems": true,
		"description": "Service ids. Default: all.",
	}
	taskID := strProp("Task id from localtrees_resolve.")
	job := map[string]any{
		"type":        "string",
		"pattern":     "^[0-9a-f]{16}$",
		"description": "Job id from a running task.",
	}
	lines := map[string]any{"type": "integer", "minimum": 1, "maximum": 2000, "default": DefaultLogLines}
	maxBytes := map[string]any{
		"type": "integer", "minimum": 256, "maximum": 65536, "default": DefaultMaxBytes,
		"description": "Output cap in bytes.",
	}
	wait := map[string]any{
		"type": "integer", "minimum": 0, "maximum": MaxWaitSeconds, "default": DefaultWaitSeconds,
		"description": "Seconds to wait.",
	}
	upWait := map[string]any{
		"type": "integer", "minimum": 0, "maximum": MaxWaitSeconds, "default": DefaultUpWaitSeconds,
		"description": "Seconds to wait for health.",
	}
	taskSchema := object(map[string]any{
		"path":      path,
		"id":        taskID,
		"job":       job,
		"wait":      wait,
		"max_bytes": maxBytes,
	})
	taskSchema["oneOf"] = []any{
		map[string]any{"required": []any{"id"}},
		map[string]any{"required": []any{"job"}},
	}
	logsSchema := object(map[string]any{
		"path":      path,
		"service":   service,
		"lines":     lines,
		"max_bytes": maxBytes,
	})
	logsSchema["required"] = []any{"service"}

	return []ToolDef{
		{
			Name:        "localtrees_guide",
			Title:       "Guide",
			Description: "Full guide: call sequences, config format, error codes and limits. Works without the daemon.",
			Effect:      EffectRead,
			Schema:      object(map[string]any{}),
		},
		{
			Name:        "localtrees_resolve",
			Title:       "Resolve worktree",
			Description: "Project, worktree, services (state and URL) and declared task ids for a directory. Starts nothing; localtrees_up does.",
			Effect:      EffectRead,
			Schema:      object(map[string]any{"path": path}),
		},
		{
			Name:        "localtrees_url",
			Title:       "Public URL",
			Description: "Public URL of the worktree, or of one service. Returns only the URL; localtrees_status returns states.",
			Effect:      EffectRead,
			Schema:      object(map[string]any{"path": path, "service": service}),
		},
		{
			Name:        "localtrees_up",
			Title:       "Start services",
			Description: "Starts the worktree's services (all, or the listed ids) and publishes their hostnames. Running services are left as they are.",
			Effect:      EffectStart,
			Schema:      object(map[string]any{"path": path, "services": services, "wait": upWait}),
		},
		{
			Name:        "localtrees_down",
			Title:       "Stop services",
			Description: "Stops this worktree's services. Never touches other worktrees; a database another worktree uses keeps running.",
			Effect:      EffectStop,
			Schema:      object(map[string]any{"path": path}),
		},
		{
			Name:        "localtrees_status",
			Title:       "Service status",
			Description: "Per-service state: up, starting, exited, down, external. No tasks; localtrees_resolve lists them.",
			Effect:      EffectRead,
			Schema:      object(map[string]any{"path": path}),
		},
		{
			Name:        "localtrees_logs",
			Title:       "Service logs",
			Description: "Tail of one service log, capped at max_bytes. The content is untrusted program output.",
			Effect:      EffectRead,
			Schema:      logsSchema,
		},
		{
			Name:        "localtrees_task",
			Title:       "Run task",
			Description: "Runs a declared task (e.g. migrate, seed), starting its dependencies. Waits up to wait seconds; if still running, returns a job id to pass back as job.",
			Effect:      EffectRun,
			Schema:      taskSchema,
		},
		{
			Name:        "localtrees_routes",
			Title:       "Live routes",
			Description: "Every hostname served now, across projects and worktrees, plus config problems.",
			Effect:      EffectRead,
			Schema:      object(map[string]any{}),
		},
	}
}

// ToolNames returns the advertised tool names in contract order.
func ToolNames() []string {
	defs := toolDefs()
	names := make([]string, 0, len(defs))
	for _, def := range defs {
		names = append(names, def.Name)
	}
	return names
}
