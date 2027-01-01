package agygate

import (
	"slices"
	"strings"

	"github.com/vbonnet/dear-agent/agm/internal/permissionparity/piadapter"
)

// Decision is the gate's verdict on one AGY tool call.
type Decision struct {
	Allow  bool
	Reason string
}

// piToolNames maps AGY tool names onto the Pi tool names whose permission
// targets piadapter already knows: the names AGY documents for its hooks, plus
// the ones earlier AGY and Gemini CLI builds used, so an older install is
// matched instead of denied. A name missing here is treated as a custom tool
// and needs an exact allowlist entry.
var piToolNames = map[string]string{
	"run_command":                "bash",
	"run_shell_command":          "bash",
	"read_file":                  "read",
	"read_many_files":            "read",
	"view_file":                  "read",
	"write_file":                 "write",
	"write_to_file":              "write",
	"edit_file":                  "edit",
	"replace":                    "edit",
	"replace_file_content":       "edit",
	"multi_replace_file_content": "edit",
	"grep_search":                "grep",
	"search_file_content":        "grep",
	"find_by_name":               "find",
	"glob":                       "find",
	"list_dir":                   "ls",
	"list_directory":             "ls",
	"read_url_content":           "web_fetch",
	"web_fetch":                  "web_fetch",
	"search_web":                 "web_search",
	"google_web_search":          "web_search",
}

// readOnlyPiTools are allowed in a gated session without an allowlist entry,
// matching Claude Code, where reads and searches never prompt.
var readOnlyPiTools = map[string]bool{"read": true, "grep": true, "find": true, "ls": true}

// mcpCallTool is the AGY tool that MCP calls go through by default; the server
// and tool it reaches are arguments. A server configured as eager exposes its
// tools as mcp_<server>_<tool> instead.
const mcpCallTool = "call_mcp_tool"

var (
	mcpServerKeys = []string{"ServerName"}
	mcpToolKeys   = []string{"ToolName"}
)

// taskTool reaches the commands AGY moved to the background. Each was already
// allowed as a run_command, so reading its state needs no entry of its own,
// just as Claude Code never prompts for the output of a background command.
// Sending input to a task or killing it does.
const taskTool = "manage_task"

var readOnlyTaskActions = map[string]bool{"list": true, "status": true}

var taskActionKeys = []string{"Action"}

var commandKeys = []string{"CommandLine", "command"}

var pathKeys = []string{
	"Path", "AbsolutePath", "TargetFile", "DirectoryPath", "SearchPath",
	"file_path", "path", "absolute_path", "dir_path",
}

// Decide applies the session policy to one AGY tool call.
func Decide(policy Policy, toolName string, input map[string]any) Decision {
	if !policy.Gated {
		return Decision{Allow: true, Reason: "AGY native permissions apply in this mode"}
	}
	name := strings.TrimSpace(toolName)
	if name == mcpCallTool {
		name = mcpToolName(input)
	}
	if action, _ := soleString(input, taskActionKeys); name == taskTool && readOnlyTaskActions[action] {
		return Decision{Allow: true, Reason: "read-only look at a background command"}
	}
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

// mcpToolName names an MCP call the way AGM's allowlist does. It returns "",
// which nothing allows, when either part is missing or given two values, or
// when a server name contains the separator and could pass for another
// server's tool.
func mcpToolName(input map[string]any) string {
	server, _ := soleString(input, mcpServerKeys)
	tool, _ := soleString(input, mcpToolKeys)
	if server == "" || tool == "" || strings.Contains(server, "__") {
		return ""
	}
	return "mcp__" + server + "__" + tool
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
		target, isMCP := strings.CutPrefix(entry, "mcp__")
		server, tool, namesTool := strings.Cut(target, "__")
		if !isMCP || server == "" {
			continue
		}
		if namesTool && name == "mcp_"+server+"_"+tool {
			return true
		}
		if !namesTool && (strings.HasPrefix(name, entry+"__") || eagerToolOf(server, name)) {
			return true
		}
	}
	return false
}

// eagerToolOf reports whether an eager MCP tool can only belong to server. One
// underscore separates the two parts, so "mcp_a_b_c" may be tool b_c of server
// a or tool c of server a_b, and an entry for either server does not cover it.
func eagerToolOf(server, name string) bool {
	owner, tool, ok := strings.Cut(strings.TrimPrefix(name, "mcp_"), "_")
	return ok && strings.HasPrefix(name, "mcp_") && owner == server && tool != "" && !strings.Contains(tool, "_")
}

func piCall(name string, input map[string]any) piadapter.ToolCall {
	mapped := piToolNames[strings.ToLower(name)]
	projected := map[string]any{}
	switch mapped {
	case "bash":
		if command, ok := soleString(input, commandKeys); ok {
			projected["command"] = command
		}
	default:
		if path, ok := soleString(input, pathKeys); ok {
			projected["path"] = path
		}
	}
	return piadapter.ToolCall{ToolName: mapped, Input: projected}
}

// soleString returns the value the keys agree on, in any letter case. When a
// call carries two different values, the gate cannot know which one AGY acts
// on, so it reports none and only an unrestricted allowlist entry can match.
func soleString(input map[string]any, keys []string) (string, bool) {
	found, ok := "", false
	for name, argument := range input {
		value, isString := argument.(string)
		if !isString || !slices.ContainsFunc(keys, func(key string) bool { return strings.EqualFold(key, name) }) {
			continue
		}
		if ok && value != found {
			return "", false
		}
		found, ok = value, true
	}
	return found, ok
}
