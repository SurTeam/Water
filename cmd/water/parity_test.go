package main

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// TestControlSurfaceParity enforces four-way alignment across:
//  1. CLI implementation & help (`usageText()` / `water help` / `water --help`)
//  2. MCP tool definitions (`newMCPServer("").toolDefinitions()`)
//  3. Skill specification (`.agents/skills/water-control/SKILL.md`)
//  4. Control API documentation (`docs/control-api.md`)
//
// Any addition, rename, or removal in one surface must be synchronized across
// all others so drift fails tests automatically.
func TestControlSurfaceParity(t *testing.T) {
	skillPath := filepath.Join("..", "..", ".agents", "skills", "water-control", "SKILL.md")
	skillBytes, err := os.ReadFile(skillPath)
	if err != nil {
		t.Fatalf("read skill %s: %v", skillPath, err)
	}
	skillText := string(skillBytes)

	usage := usageText()

	// 1. Top-level entrypoints must appear in both `water --help` and SKILL.md.
	topLevelTokens := []string{
		"water tui",
		"water mcp",
		"water help",
		"--help",
		"water ctl",
		"water ctl agent run",
		"water ctl worktree create",
		"water ctl worktree list",
		"water ctl worktree remove",
	}
	for _, token := range topLevelTokens {
		if !strings.Contains(usage, token) {
			t.Errorf("usageText() missing %q", token)
		}
	}
	for _, token := range []string{"water tui", "water mcp", "water help", "water --help", "water ctl"} {
		if !strings.Contains(skillText, token) {
			t.Errorf("SKILL.md missing top-level entrypoint %q", token)
		}
	}

	// 2. Every registered MCP tool must be documented in SKILL.md.
	srv := newMCPServer("")
	defer srv.Close()
	defs := srv.toolDefinitions()
	registered := make(map[string]bool, len(defs))
	for _, def := range defs {
		registered[def.Name] = true
		if !strings.Contains(skillText, "`"+def.Name+"`") {
			t.Errorf("MCP tool %q is registered in mcp.go but missing from SKILL.md", def.Name)
		}
	}

	// 3. Every backticked `water_<tool>` identifier in SKILL.md must exist in MCP.
	re := regexp.MustCompile("`(water_[a-z][a-z0-9_]*)`")
	matches := re.FindAllStringSubmatch(skillText, -1)
	var ghosts []string
	seen := make(map[string]bool)
	for _, m := range matches {
		name := m[1]
		if seen[name] {
			continue
		}
		seen[name] = true
		if !registered[name] {
			ghosts = append(ghosts, name)
		}
	}
	if len(ghosts) > 0 {
		sort.Strings(ghosts)
		t.Errorf("SKILL.md references MCP tools not registered in mcp.go: %v", ghosts)
	}

	// 4. Control API doc must document the four-way parity rule and water help/mcp.
	docPath := filepath.Join("..", "..", "docs", "control-api.md")
	docBytes, err := os.ReadFile(docPath)
	if err != nil {
		t.Fatalf("read %s: %v", docPath, err)
	}
	docText := string(docBytes)
	for _, token := range []string{"water help", "water --help", "water mcp", "SKILL.md", "TestControlSurfaceParity"} {
		if !strings.Contains(docText, token) {
			t.Errorf("docs/control-api.md missing %q", token)
		}
	}
}
