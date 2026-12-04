package main

import (
	"reflect"
	"testing"

	"localtrees/internal/mcp"
)

// The MCP contract has one source of truth: the table in internal/mcp. This
// locks the advertised set so a partial rename cannot ship a tool that the
// handler no longer serves.
func TestMCPToolsAreExactlyTheNineLocalTreesTools(t *testing.T) {
	want := []string{
		"localtrees_guide", "localtrees_resolve", "localtrees_url",
		"localtrees_up", "localtrees_down", "localtrees_status",
		"localtrees_logs", "localtrees_task", "localtrees_routes",
	}
	if got := mcp.ToolNames(); !reflect.DeepEqual(got, want) {
		t.Fatalf("mcp.ToolNames() = %v, want exactly %v", got, want)
	}
}
