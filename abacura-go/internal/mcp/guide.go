package mcp

import (
	_ "embed"
	"strings"
)

//go:embed docs/mcp_guide.md
var mcpGuideMD string

//go:embed docs/lua_scripting.md
var luaScriptingMD string

// InitializeInstructions is returned in the MCP `initialize` response so any MCP-compliant
// agent immediately knows how to interact with Abacura and where to read full Lua/MCP docs.
const InitializeInstructions = `Abacura Go MCP Server — live MUD client telemetry, FTS5 log search, Atlas pathfinding, and Lua 5.1 automation.

Quick orientation:
- Inspect sessions first with list_sessions, get_session_state, get_gmcp, get_items, get_recent_logs, search_logs, get_perf, and find_path.
- Mutating tools (send_command, queue_command) enforce per-session autonomy guardrails (read-only / confirm / autonomous; user kill switch is Ctrl+X).
- Before writing or debugging personal Lua scripts (~/.config/abacura/scripts/, auto-hot-reloaded on save), read the built-in guides via:
  * Tool: get_guide({"topic": "all" | "mcp" | "lua"})
  * MCP Resources: abacura://docs/guide, abacura://docs/mcp, abacura://docs/lua
  * Plain HTTP on this same port: GET /docs, GET /docs/mcp, GET /docs/lua`

// GuideMarkdown returns the embedded documentation for the requested topic ("all", "mcp", or "lua").
func GuideMarkdown(topic string) string {
	switch strings.ToLower(strings.TrimSpace(topic)) {
	case "mcp", "overview", "tools":
		return strings.TrimSpace(mcpGuideMD) + "\n"
	case "lua", "scripting", "scripts":
		return strings.TrimSpace(luaScriptingMD) + "\n"
	default:
		return strings.TrimSpace(mcpGuideMD) + "\n\n---\n\n" + strings.TrimSpace(luaScriptingMD) + "\n"
	}
}

func docResources() []map[string]any {
	return []map[string]any{
		{
			"uri":         "abacura://docs/guide",
			"name":        "Abacura Agent Guide (MCP + Lua Scripting)",
			"description": "Complete onboarding guide covering Abacura MCP tools, autonomy guardrails, and the full Lua 5.1 scripting API.",
			"mimeType":    "text/markdown",
		},
		{
			"uri":         "abacura://docs/mcp",
			"name":        "Abacura MCP Interaction & Guardrails Guide",
			"description": "Endpoints, MCP tools, autonomy modes, and agent debugging workflow.",
			"mimeType":    "text/markdown",
		},
		{
			"uri":         "abacura://docs/lua",
			"name":        "Abacura Lua 5.1 Scripting API Reference",
			"description": "Complete reference for triggers, events, queues, state persistence, Atlas, UI panels, hot-reload patterns, and Kallisti globals.",
			"mimeType":    "text/markdown",
		},
	}
}

func getGuideToolDef() map[string]any {
	return map[string]any{
		"name":        "get_guide",
		"description": "Return Abacura's built-in onboarding & reference documentation covering MCP tools, autonomy guardrails, and the complete Lua 5.1 scripting API.",
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"topic": map[string]any{
					"type":        "string",
					"enum":        []string{"all", "mcp", "lua"},
					"description": "Which guide to return: 'all' (combined MCP + Lua), 'mcp' (MCP tools & guardrails), or 'lua' (full Lua scripting API reference). Defaults to 'all'.",
				},
			},
		},
	}
}
