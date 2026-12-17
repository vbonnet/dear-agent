package agygate

import (
	"strings"

	"github.com/vbonnet/dear-agent/agm/internal/permissionparity/piadapter"
)

// Decision is the gate's verdict on one AGY tool call.
type Decision struct {
	Allow  bool
	Reason string
}

// piToolNames maps AGY tool names onto the Pi tool names whose permission
// targets piadapter already knows. AGY's own hook payloads use Claude-style
// names (the repository's .agents hooks match "Bash"); the Gemini CLI names are
// accepted too so a rename upstream does not silently fall through. A name
// missing here is treated as a custom tool and needs an exact allowlist entry.
var piToolNames = map[string]string{
	"bash":                 "bash",
	"run_shell_command":    "bash",
	"run_command":          "bash",
	"read":                 "read",
	"read_file":            "read",
	"read_many_files":      "read",
	"view_file":            "read",
	"write":                "write",
	"write_file":           "write",
	"write_to_file":        "write",
	"edit":                 "edit",
	"multiedit":            "edit",
	"replace":              "edit",
	"edit_file":            "edit",
	"replace_file_content": "edit",
	"grep":                 "grep",
	"search_file_content":  "grep",
	"grep_search":          "grep",
	"glob":                 "find",
	"find_by_name":         "find",
	"ls":                   "ls",
	"list_directory":       "ls",
	"list_dir":             "ls",
	"webfetch":             "web_fetch",
	"web_fetch":            "web_fetch",
	"read_url_content":     "web_fetch",
	"websearch":            "web_search",
	"google_web_search":    "web_search",
	"search_web":           "web_search",
}

// readOnlyPiTools are allowed in a gated session without an allowlist entry,
// matching Claude Code, where reads and searches never prompt.
var readOnlyPiTools = map[string]bool{"read": true, "grep": true, "find": true, "ls": true}

var commandKeys = []string{"command", "CommandLine", "cmd"}

var pathKeys = []string{
	"file_path", "path", "absolute_path", "dir_path",
	"AbsolutePath", "TargetFile", "DirectoryPath", "SearchPath",
}

// Decide applies the session policy to one AGY tool call.
func Decide(policy Policy, toolName string, input map[string]any) Decision {
	if !policy.Gated {
		return Decision{Allow: true, Reason: "AGY native permissions apply in this mode"}
	}
	name := strings.TrimSpace(toolName)
	if _, known := piToolNames[strings.ToLower(name)]; !known {
		if customToolAllowed(policy.Allow, name) {
			return Decision{Allow: true, Reason: "tool is named by the AGM permission policy"}
		}
		return Decision{Reason: "tool is not named by this session's AGM permission policy"}
	}
	call := piCall(name, input)
	if readOnlyPiTools[call.ToolName] {
		return Decision{Allow: true, Reason: "read-only tool"}
	}
	if piadapter.PolicyAllows(policy.Allow, call) {
		return Decision{Allow: true, Reason: "tool call matches the AGM permission policy"}
	}
	return Decision{Reason: "tool call is not allowed by this session's AGM permission policy"}
}

// customToolAllowed matches MCP and other custom tools the way Claude Code
// does: an entry naming the exact tool, or an "mcp__<server>" entry for every
// tool of that server. Nothing else, so an unknown tool fails closed.
func customToolAllowed(allow []string, name string) bool {
	if name == "" {
		return false
	}
	for _, entry := range allow {
		entry = strings.TrimSpace(entry)
		if entry == name {
			return true
		}
		if strings.HasPrefix(entry, "mcp__") && !strings.Contains(strings.TrimPrefix(entry, "mcp__"), "__") &&
			strings.HasPrefix(name, entry+"__") {
			return true
		}
	}
	return false
}

func piCall(name string, input map[string]any) piadapter.ToolCall {
	mapped := piToolNames[strings.ToLower(name)]
	projected := map[string]any{}
	switch mapped {
	case "bash":
		if command, ok := firstString(input, commandKeys); ok {
			projected["command"] = command
		}
	default:
		if path, ok := firstString(input, pathKeys); ok {
			projected["path"] = path
		}
	}
	return piadapter.ToolCall{ToolName: mapped, Input: projected}
}

func firstString(input map[string]any, keys []string) (string, bool) {
	for _, key := range keys {
		if value, ok := input[key].(string); ok {
			return value, true
		}
	}
	return "", false
}
