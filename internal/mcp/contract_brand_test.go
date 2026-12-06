package mcp

import (
	"strings"
	"testing"
)

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

func TestContractCarriesLocalTreesBrand(t *testing.T) {
	if got := firstLine(Instructions); got != "# LocalTrees agent contract" {
		t.Errorf("instructions heading = %q", got)
	}
	if got := firstLine(Guide); got != "# LocalTrees operator guide" {
		t.Errorf("guide heading = %q", got)
	}
	for _, txt := range []string{Instructions, Guide} {
		if strings.Contains(txt, "devstack_") {
			t.Errorf("contract still references legacy devstack_ tools")
		}
	}
}
