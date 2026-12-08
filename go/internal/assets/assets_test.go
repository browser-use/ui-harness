package assets

import (
	"strings"
	"testing"
)

func TestSkillAdvertisesMCPWorkflow(t *testing.T) {
	if !strings.Contains(Skill, "codex mcp add ui_harness -- ui-harness mcp") ||
		!strings.Contains(Skill, "browser_page_info") ||
		strings.Contains(Skill, "ui-harness <<") {
		t.Fatal("skill prompt must direct agents through the MCP workflow")
	}
}

func TestSkillCarriesMacOSWorkflowWithoutRepoLinks(t *testing.T) {
	if strings.Contains(Skill, "github.com/browser-use/ui-harness") ||
		!strings.Contains(Skill, "### Submit a macOS password prompt") {
		t.Fatal("guide must include the macOS workflow, because readers without repo access cannot open repository links")
	}
}
