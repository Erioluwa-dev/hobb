package mcp

import (
	"strings"
	"testing"
)

func TestBudgetDescriptionExplainsRequireLimits(t *testing.T) {
	h := newHarness(t)
	tools := h.request("tools/list", nil)["result"].(map[string]any)["tools"].([]any)
	var desc string
	for _, raw := range tools {
		tl := raw.(map[string]any)
		if tl["name"] == "budget" {
			desc, _ = tl["description"].(string)
		}
	}
	if desc == "" {
		t.Fatal("no budget description")
	}
	for _, want := range []string{"--require-limits", "exit 69", "setup failure", "silently retry"} {
		if !strings.Contains(desc, want) {
			t.Errorf("budget description lacks %q: %s", want, desc)
		}
	}
}
