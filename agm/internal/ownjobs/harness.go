package ownjobs

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/vbonnet/dear-agent/pkg/costtrack"
)

// Harness names, spelled as AGM spells them, plus two that run no model.
const (
	HarnessClaude = "claude-code"
	HarnessCodex  = "codex-cli"
	// HarnessReference applies the known answer, so every job must be solved.
	HarnessReference = "reference"
	// HarnessNothing changes nothing, so no job may be solved.
	HarnessNothing = "nothing"
)

// Harnesses lists the names New accepts.
func Harnesses() []string {
	return []string{HarnessClaude, HarnessCodex, HarnessReference, HarnessNothing}
}

// harness is how one coding tool is started without the person's own settings,
// hooks, memory, servers or web tools, and how its output is read.
type harness struct {
	binary string
	// homeVar names the variable that moves the tool's configuration to a
	// folder of the attempt's own. signInFile is the one file it starts with,
	// for a tool that keeps its sign-in there.
	homeVar, signInFile string
	// planVar and apiVar carry a sign-in in the environment. apiVar is billed
	// per use, so it is passed on only when the caller allows that.
	planVar, apiVar string
	// hosts are what the tool needs to reach its model and refresh a sign-in.
	hosts []string
	run   func(model, effort string) []string
	// signIn prints how the tool is signed in; onPlan and onAPI read that.
	signIn        []string
	onPlan, onAPI func(output []byte) bool
	signInHelp    string
	usage         func(output []byte, rate *costtrack.Pricing) (usage, error)
}

type usage struct {
	tokensIn, tokensCached, tokensOut int
	costUSD                           float64
	// models that answered, when the tool says so.
	models []string
}

var modelHarnesses = map[string]harness{
	HarnessClaude: {
		binary:  "claude",
		homeVar: "CLAUDE_CONFIG_DIR",
		planVar: "CLAUDE_CODE_OAUTH_TOKEN",
		apiVar:  "ANTHROPIC_API_KEY",
		hosts:   []string{"api.anthropic.com", "platform.claude.com"},
		run: func(model, effort string) []string {
			const tools = "Bash,Read,Edit,Write,Glob,Grep"
			args := []string{
				"-p", "--model", model, "--output-format", "json", "--safe-mode", "--strict-mcp-config",
				"--disable-slash-commands", "--no-session-persistence",
				"--tools", tools, "--allowedTools", tools, "--permission-mode", "dontAsk",
			}
			if effort != "" {
				args = append(args, "--effort", effort)
			}
			return args
		},
		signIn: []string{"auth", "status", "--json"},
		onPlan: func(output []byte) bool {
			return slices.Contains([]string{"claude.ai", "oauth_token"}, claudeSignIn(output))
		},
		onAPI:      func(output []byte) bool { return claudeSignIn(output) != "" && claudeSignIn(output) != "none" },
		signInHelp: "set CLAUDE_CODE_OAUTH_TOKEN to a token from `claude setup-token`",
		usage:      claudeUsage,
	},
	HarnessCodex: {
		binary:     "codex",
		homeVar:    "CODEX_HOME",
		signInFile: "auth.json",
		apiVar:     "CODEX_API_KEY",
		hosts:      []string{"chatgpt.com", "auth.openai.com", "api.openai.com"},
		run: func(model, effort string) []string {
			// The sandbox around this process is the benchmark's; Codex's own
			// cannot start inside it on macOS.
			args := []string{
				"exec", "--model", model, "--json", "--ephemeral", "--ignore-user-config", "--ignore-rules",
				"--web-search", "disabled", "--no-subagents", "--no-read-memories",
				"--sandbox", "danger-full-access", "-c", "project_doc_max_bytes=0",
			}
			if effort != "" {
				args = append(args, "--effort", effort)
			}
			return append(args, "-")
		},
		signIn:     []string{"login", "status"},
		onPlan:     func(output []byte) bool { return bytes.Contains(output, []byte("using ChatGPT")) },
		onAPI:      func(output []byte) bool { return bytes.Contains(output, []byte("Logged in")) },
		signInHelp: "run `CODEX_HOME=%s codex login`",
		usage:      codexUsage,
	},
}

func claudeSignIn(output []byte) string {
	var status struct {
		Method   string `json:"authMethod"`
		Provider string `json:"apiProvider"`
	}
	if json.Unmarshal(output, &status) != nil || status.Provider != "firstParty" {
		return ""
	}
	return status.Method
}

func claudeUsage(output []byte, _ *costtrack.Pricing) (usage, error) {
	var result struct {
		IsError bool    `json:"is_error"`
		Subtype string  `json:"subtype"`
		Result  string  `json:"result"`
		CostUSD float64 `json:"total_cost_usd"`
		Usage   struct {
			Input       int `json:"input_tokens"`
			CacheWrites int `json:"cache_creation_input_tokens"`
			CacheReads  int `json:"cache_read_input_tokens"`
			Output      int `json:"output_tokens"`
		} `json:"usage"`
		Models map[string]any `json:"modelUsage"`
	}
	if err := json.Unmarshal(output, &result); err != nil {
		return usage{}, fmt.Errorf("claude printed no result: %w", err)
	}
	used := usage{
		tokensIn:     result.Usage.Input + result.Usage.CacheWrites + result.Usage.CacheReads,
		tokensCached: result.Usage.CacheReads,
		tokensOut:    result.Usage.Output,
		costUSD:      result.CostUSD,
	}
	for model := range result.Models {
		used.models = append(used.models, model)
	}
	slices.Sort(used.models)
	if result.IsError {
		return used, fmt.Errorf("claude failed (%s): %s", result.Subtype, result.Result)
	}
	return used, nil
}

// codexUsage adds up the turns of a `codex exec --json` stream. Codex reports
// tokens but no price.
func codexUsage(output []byte, rate *costtrack.Pricing) (usage, error) {
	var used usage
	var failure error
	finished := false
	lines := bufio.NewScanner(bytes.NewReader(output))
	lines.Buffer(nil, 64<<20)
	for lines.Scan() {
		var event struct {
			Type  string `json:"type"`
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
			Usage struct {
				Input  int `json:"input_tokens"`
				Cached int `json:"cached_input_tokens"`
				Output int `json:"output_tokens"`
			} `json:"usage"`
		}
		if json.Unmarshal(lines.Bytes(), &event) != nil {
			continue // not an event
		}
		switch event.Type {
		case "turn.completed":
			finished = true
			used.tokensIn += event.Usage.Input
			used.tokensCached += event.Usage.Cached
			used.tokensOut += event.Usage.Output
		case "turn.failed":
			failure = fmt.Errorf("codex failed: %s", event.Error.Message)
		}
	}
	if rate != nil {
		used.costUSD = (float64(used.tokensIn-used.tokensCached)*rate.Input +
			float64(used.tokensCached)*rate.CacheRead + float64(used.tokensOut)*rate.Output) / 1e6
	}
	switch {
	case lines.Err() != nil:
		return used, lines.Err()
	case failure != nil:
		return used, failure
	case !finished:
		return used, errors.New("codex finished no turn")
	}
	return used, nil
}

// answeredBy reports whether model is among those that answered. A provider
// may hand a request to another model, whose score would then be booked here.
func (u usage) answeredBy(model string) bool {
	model, _, _ = strings.Cut(model, "[")
	return len(u.models) == 0 || slices.ContainsFunc(u.models, func(m string) bool { return strings.Contains(m, model) })
}
