package hobb

import (
	"strings"
	"testing"
)

func TestSkillExplainsRequireLimits(t *testing.T) {
	for _, want := range []string{"--require-limits", "exit 69", "setup failure", "silently retry"} {
		if !strings.Contains(Skill, want) {
			t.Errorf("skill lacks %q", want)
		}
	}
}
