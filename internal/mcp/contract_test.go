package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

// newTestSession connects an SDK in-memory client to a server built by
// NewServer. It is the public interface the contract tests exercise.
func newTestSession(t *testing.T, h Handler) *sdkmcp.ClientSession {
	t.Helper()
	ctx := context.Background()
	srv := NewServer("test", h)
	st, ct := sdkmcp.NewInMemoryTransports()
	ss, err := srv.Connect(ctx, st, nil)
	if err != nil {
		t.Fatalf("server connect: %v", err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	cs, err := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

type wantTool struct {
	name   string
	effect string
}

var wantTools = []wantTool{
	{"localtrees_guide", "read"},
	{"localtrees_resolve", "read"},
	{"localtrees_url", "read"},
	{"localtrees_up", "start"},
	{"localtrees_down", "stop"},
	{"localtrees_status", "read"},
	{"localtrees_logs", "read"},
	{"localtrees_task", "run"},
	{"localtrees_routes", "read"},
}

func TestToolsAreExactlyTheNineContractTools(t *testing.T) {
	cs := newTestSession(t, func(context.Context, string, map[string]any) Result { return Result{Text: "ok"} })
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if len(res.Tools) != len(wantTools) {
		t.Fatalf("tools = %d, want %d", len(res.Tools), len(wantTools))
	}
	seen := map[string]bool{}
	for _, tool := range res.Tools {
		seen[tool.Name] = true
	}
	for _, want := range wantTools {
		if !seen[want.name] {
			t.Errorf("missing tool %q", want.name)
		}
	}
}

func TestToolsListBudget(t *testing.T) {
	cs := newTestSession(t, func(context.Context, string, map[string]any) Result { return Result{Text: "ok"} })
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	raw, err := json.Marshal(res.Tools)
	if err != nil {
		t.Fatalf("marshal tools: %v", err)
	}
	t.Logf("tools/list definitions array: %d bytes", len(raw))
	if len(raw) > 4900 {
		t.Errorf("tools/list definitions = %d bytes, want <= 4900", len(raw))
	}
}

func TestToolTitlesAnnotationsAndSchemas(t *testing.T) {
	cs := newTestSession(t, func(context.Context, string, map[string]any) Result { return Result{Text: "ok"} })
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	byName := map[string]*sdkmcp.Tool{}
	for _, tool := range res.Tools {
		byName[tool.Name] = tool
	}
	for _, want := range wantTools {
		tool := byName[want.name]
		if tool == nil {
			t.Fatalf("missing tool %q", want.name)
		}
		if tool.Title == "" {
			t.Errorf("%s: missing title", want.name)
		}
		a := tool.Annotations
		if a == nil {
			t.Errorf("%s: missing annotations", want.name)
			continue
		}
		if a.Title != tool.Title {
			t.Errorf("%s: annotations.title = %q, want %q", want.name, a.Title, tool.Title)
		}
		if a.DestructiveHint == nil {
			t.Errorf("%s: destructiveHint is not explicit", want.name)
		}
		if a.OpenWorldHint == nil {
			t.Errorf("%s: openWorldHint is not explicit", want.name)
		}
		var wantRO, wantDestructive, wantIdem bool
		switch want.effect {
		case "read":
			wantRO, wantDestructive, wantIdem = true, false, true
		case "start":
			wantRO, wantDestructive, wantIdem = false, false, true
		case "stop":
			wantRO, wantDestructive, wantIdem = false, true, true
		case "run":
			wantRO, wantDestructive, wantIdem = false, true, false
		default:
			t.Fatalf("unknown effect %q", want.effect)
		}
		if a.ReadOnlyHint != wantRO {
			t.Errorf("%s: readOnlyHint = %v, want %v", want.name, a.ReadOnlyHint, wantRO)
		}
		if a.DestructiveHint != nil && *a.DestructiveHint != wantDestructive {
			t.Errorf("%s: destructiveHint = %v, want %v", want.name, *a.DestructiveHint, wantDestructive)
		}
		if a.IdempotentHint != wantIdem {
			t.Errorf("%s: idempotentHint = %v, want %v", want.name, a.IdempotentHint, wantIdem)
		}
		if a.OpenWorldHint != nil && *a.OpenWorldHint {
			t.Errorf("%s: openWorldHint = true, want false", want.name)
		}

		schema, ok := tool.InputSchema.(map[string]any)
		if !ok {
			t.Errorf("%s: input schema is %T, want object", want.name, tool.InputSchema)
			continue
		}
		if schema["type"] != "object" {
			t.Errorf("%s: schema type = %v, want object", want.name, schema["type"])
		}
		if got, ok := schema["additionalProperties"]; !ok || got != false {
			t.Errorf("%s: additionalProperties = %v (present=%v), want false", want.name, got, ok)
		}
	}
}

// localtrees_up advertises the same wait range the handler enforces.
func TestUpToolAdvertisesWait(t *testing.T) {
	cs := newTestSession(t, func(context.Context, string, map[string]any) Result { return Result{Text: "ok"} })
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	for _, tool := range res.Tools {
		if tool.Name != "localtrees_up" {
			continue
		}
		schema, ok := tool.InputSchema.(map[string]any)
		if !ok {
			t.Fatalf("up input schema is %T, want object", tool.InputSchema)
		}
		props, ok := schema["properties"].(map[string]any)
		if !ok {
			t.Fatalf("up schema has no properties: %+v", schema)
		}
		wait, ok := props["wait"].(map[string]any)
		if !ok {
			t.Fatalf("up schema has no wait property: %+v", props)
		}
		for key, want := range map[string]float64{
			"minimum": 0,
			"maximum": float64(MaxWaitSeconds),
			"default": float64(DefaultUpWaitSeconds),
		} {
			if got, ok := wait[key].(float64); !ok || got != want {
				t.Errorf("up wait %s = %v, want %v", key, wait[key], want)
			}
		}
		return
	}
	t.Fatal("localtrees_up is not advertised")
}

func TestContractIsEnglishOnly(t *testing.T) {
	cs := newTestSession(t, func(context.Context, string, map[string]any) Result { return Result{Text: "ok"} })
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	raw, err := json.Marshal(res.Tools)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	for _, r := range []rune{'á', 'é', 'í', 'ó', 'ú', 'ñ', '¿', '¡'} {
		if strings.ContainsRune(string(raw), r) {
			t.Errorf("tools contract contains non-ASCII Spanish letter %q", r)
		}
	}
}

func TestInitializeInstructions(t *testing.T) {
	cs := newTestSession(t, func(context.Context, string, map[string]any) Result { return Result{Text: "ok"} })
	init := cs.InitializeResult()
	if init == nil || init.Instructions == "" {
		t.Fatal("initialize result has no instructions")
	}
	text := init.Instructions
	for _, want := range []string{"NEVER", "localtrees_url", "localtrees_logs", "http://"} {
		if !strings.Contains(text, want) {
			t.Errorf("instructions do not mention %q", want)
		}
	}
	if strings.Contains(text, "https://") {
		t.Error("instructions still advertise https://")
	}
	if len(text) > 2600 {
		t.Errorf("instructions = %d bytes, want <= 2600", len(text))
	}
}

func TestLogsRequiresService(t *testing.T) {
	calls := 0
	cs := newTestSession(t, func(context.Context, string, map[string]any) Result {
		calls++
		return Result{Text: "ok"}
	})
	res, err := cs.CallTool(context.Background(), &sdkmcp.CallToolParams{
		Name:      "localtrees_logs",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if !res.IsError {
		t.Error("logs without service was not rejected")
	}
	if calls != 0 {
		t.Errorf("handler was called %d times, want 0", calls)
	}
}

func TestTaskRequiresIDOrJob(t *testing.T) {
	calls := 0
	cs := newTestSession(t, func(context.Context, string, map[string]any) Result {
		calls++
		return Result{Text: "ok"}
	})
	res, err := cs.CallTool(context.Background(), &sdkmcp.CallToolParams{
		Name:      "localtrees_task",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if !res.IsError {
		t.Error("task without id or job was not rejected")
	}
	if calls != 0 {
		t.Errorf("handler was called %d times, want 0", calls)
	}
}

func TestErrorResultRoundTrips(t *testing.T) {
	cs := newTestSession(t, func(context.Context, string, map[string]any) Result {
		return ErrorResult(CodeNoURL, "web has no URL", &Next{Tool: "localtrees_up", Args: map[string]any{"services": []string{"web"}}}, nil)
	})
	res, err := cs.CallTool(context.Background(), &sdkmcp.CallToolParams{Name: "localtrees_guide", Arguments: map[string]any{}})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if !res.IsError {
		t.Fatal("error result did not set isError")
	}
	var body struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
			Next    *struct {
				Tool string         `json:"tool"`
				Args map[string]any `json:"args"`
			} `json:"next"`
		} `json:"error"`
	}
	text := res.Content[0].(*sdkmcp.TextContent).Text
	if err := json.Unmarshal([]byte(text), &body); err != nil {
		t.Fatalf("decode error text %q: %v", text, err)
	}
	if body.Error.Code != CodeNoURL {
		t.Errorf("code = %q, want %q", body.Error.Code, CodeNoURL)
	}
	if body.Error.Next == nil || body.Error.Next.Tool != "localtrees_up" {
		t.Errorf("next = %+v, want localtrees_up", body.Error.Next)
	}
}

// The proxy listens on both loopback stacks on port 7080 by default; the
// contract must say so, because a URL without the port only works on :80.
func TestInstructionsDescribeProxyPort(t *testing.T) {
	for _, want := range []string{"7080", "127.0.0.1", "::1", "Host"} {
		if !strings.Contains(Instructions, want) {
			t.Errorf("instructions do not mention %q", want)
		}
	}
}

func TestGuideDescribesProxyPort(t *testing.T) {
	for _, want := range []string{"7080", "127.0.0.1", "::1"} {
		if !strings.Contains(Guide, want) {
			t.Errorf("guide does not mention %q", want)
		}
	}
}

func TestUntrustedResultCarriesProvenance(t *testing.T) {
	cs := newTestSession(t, func(context.Context, string, map[string]any) Result {
		return Result{Text: "program output", Untrusted: true}
	})
	res, err := cs.CallTool(context.Background(), &sdkmcp.CallToolParams{Name: "localtrees_guide", Arguments: map[string]any{}})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	meta := res.GetMeta()
	prov, ok := meta["provenance"].(map[string]any)
	if !ok {
		t.Fatalf("provenance missing from _meta: %+v", meta)
	}
	if prov["untrusted_content"] != true {
		t.Errorf("untrusted_content = %v, want true", prov["untrusted_content"])
	}
}
