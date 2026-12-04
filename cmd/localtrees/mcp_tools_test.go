package main

import (
	"reflect"
	"testing"
)

// The MCP surface has two sources of truth: the advertised tools and the
// handler switch. This locks the advertised set so a partial rename cannot
// ship tools that fall through the switch.
func TestMCPToolsAreExactlyTheNineLocalTreesTools(t *testing.T) {
	want := []string{
		"localtrees_guide", "localtrees_resolve", "localtrees_url",
		"localtrees_up", "localtrees_down", "localtrees_status",
		"localtrees_logs", "localtrees_task", "localtrees_routes",
	}
	var got []string
	for _, tool := range mcpTools() {
		got = append(got, tool.Name)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("mcpTools() = %v, want exactly %v", got, want)
	}
}
