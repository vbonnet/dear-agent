// Command pretool-supervisor-guard is a PreToolUse hook that keeps
// VROOM supervisors out of implementation work.
//
// A supervisor (Meta-Orchestrator, Orchestrator, Overseer) coordinates workers.
// When it does the work itself, two things go wrong. It can raise a permission
// modal that a detached session cannot answer, which wedges the supervisor and
// stalls dispatch for the whole mesh; and it spends on implementation detail
// the context window its coordination role depends on. The role prompts already
// asked supervisors not to do this and it happened anyway, so the rule is
// enforced here instead of being left to prose.
//
// The hook reads the PreToolUse JSON envelope from stdin. It acts only when the
// session is a supervisor (see fsguard.DetectSupervisor); every worker session
// is passed through untouched, so worker capability is unchanged. For a
// supervisor it refuses the file-mutation tools (Edit / Write / MultiEdit /
// NotebookEdit) outside the control-plane roots, and refuses Bash commands that
// mutate the filesystem or a git repository. Read, inspect, dispatch, and
// comment tools are untouched.
//
// Unlike the write guards, this hook has no graduated enforcement. It always
// hard-blocks (AGY JSON denial or exit 2), and never emits permissionDecision "ask": an "ask"
// would raise exactly the modal the rule exists to prevent. FSGUARD_ENFORCEMENT
// is deliberately not consulted.
//
// The hook fails open on anything it cannot read: a malformed envelope, an
// unknown tool, or a command the tokenizer cannot parse all exit 0, so a bug
// here can never brick a supervisor's read and dispatch path.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/vbonnet/dear-agent/internal/fsguard"
)

type envelope struct {
	ToolName  string          `json:"tool_name"`
	CWD       string          `json:"cwd"`
	ToolInput json.RawMessage `json:"tool_input"`
	ToolCall  struct {
		Name string
		Args struct{ CommandLine, Path, TargetFile string }
	}
}

func main() {
	os.Exit(run(os.Stdin, os.Stdout, os.Stderr, os.Getenv))
}

func run(in io.Reader, out, errOut io.Writer, getenv func(string) string) int {
	var env envelope
	if err := json.NewDecoder(in).Decode(&env); err != nil {
		return 0 // unparseable -> fail open
	}

	identity, isSupervisor := fsguard.DetectSupervisor(getenv)
	if !isSupervisor {
		return 0 // worker session: not this hook's concern
	}

	g := fsguard.New()
	if env.ToolCall.Name != "" {
		return runAGY(g, env, identity, out)
	}
	var input struct {
		Command      string
		FilePath     string `json:"file_path"`
		Path         string
		NotebookPath string `json:"notebook_path"`
	}
	if err := json.Unmarshal(env.ToolInput, &input); err != nil && env.ToolName != "apply_patch" {
		return 0
	}
	var msg string
	switch env.ToolName {
	case "Edit", "Write", "MultiEdit", "NotebookEdit":
		path := firstNonEmpty(input.FilePath, input.Path, input.NotebookPath)
		if path == "" {
			return 0 // nothing to judge
		}
		_, msg = g.CheckSupervisorWrite(identity, env.ToolName, path, env.CWD)
	case "apply_patch":
		// The patch itself is implementation work, even without readable targets.
		_, msg = g.CheckSupervisorWrite(identity, env.ToolName, "", env.CWD)
	case "Bash":
		_, msg = g.CheckSupervisorCommand(identity, input.Command, env.CWD)
	}
	if msg != "" {
		_, _ = fmt.Fprintln(errOut, msg)
		return 2
	}
	return 0
}

// AGY ignores nonzero exits. A denial must be a successful JSON response.
func runAGY(g *fsguard.Guard, env envelope, identity string, out io.Writer) int {
	call := env.ToolCall
	var msg string
	switch call.Name {
	case "run_command":
		_, msg = g.CheckSupervisorCommand(identity, call.Args.CommandLine, env.CWD)
	case "write_file", "edit_file", "write_to_file", "replace_file_content", "multi_replace_file_content":
		path := firstNonEmpty(call.Args.Path, call.Args.TargetFile)
		if path == "" {
			return 0 // No target to evaluate, as for an empty Edit envelope (PSG-06).
		}
		_, msg = g.CheckSupervisorWrite(identity, call.Name, path, env.CWD)
	}
	if msg != "" {
		_ = json.NewEncoder(out).Encode(map[string]string{"decision": "deny", "reason": msg})
	}
	return 0
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
