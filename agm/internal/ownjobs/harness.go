package ownjobs

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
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
	// usage reads what the tool printed and, in its settings folder, wrote. An
	// error is the tool's own failure.
	usage func(output io.Reader, settings fs.FS, rate *costtrack.Pricing) (usage, error)
}

type usage struct {
	tokensIn, tokensCached, tokensOut int
	costUSD                           float64
	// unknown says that the tool ended without an account of what it used. The
	// numbers are then too low.
	unknown bool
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
				"exec", "--model", model, "--json", "--ignore-user-config", "--ignore-rules",
				"--web-search", "disabled", "--no-subagents", "--no-read-memories",
				"--sandbox", "danger-full-access", "-c", "project_doc_max_bytes=0",
			}
			if effort != "" {
				args = append(args, "--effort", effort)
			}
			return append(args, "-")
		},
		signIn: []string{"login", "status"},
		onPlan: func(output []byte) bool { return bytes.Contains(output, []byte("using ChatGPT")) },
		onAPI: func(output []byte) bool {
			// Codex takes a key from the environment without saying so here.
			return bytes.Contains(output, []byte("Logged in")) ||
				bytes.Contains(output, []byte("Not logged in")) && os.Getenv("CODEX_API_KEY") != ""
		},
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

func claudeUsage(output io.Reader, _ fs.FS, _ *costtrack.Pricing) (usage, error) {
	var result struct {
		IsError bool     `json:"is_error"`
		Subtype string   `json:"subtype"`
		Result  string   `json:"result"`
		CostUSD *float64 `json:"total_cost_usd"`
		Usage   struct {
			Input       int `json:"input_tokens"`
			CacheWrites int `json:"cache_creation_input_tokens"`
			CacheReads  int `json:"cache_read_input_tokens"`
			Output      int `json:"output_tokens"`
		} `json:"usage"`
		Models map[string]any `json:"modelUsage"`
	}
	record := json.NewDecoder(output)
	if err := record.Decode(&result); err != nil {
		return usage{unknown: true}, fmt.Errorf("claude printed no result: %w", err)
	}
	used := usage{
		tokensIn:     result.Usage.Input + result.Usage.CacheWrites + result.Usage.CacheReads,
		tokensCached: result.Usage.CacheReads,
		tokensOut:    result.Usage.Output,
		unknown:      result.CostUSD == nil,
	}
	if result.CostUSD != nil {
		used.costUSD = *result.CostUSD
	}
	for model := range result.Models {
		used.models = append(used.models, model)
	}
	slices.Sort(used.models)
	if err := record.Decode(new(json.RawMessage)); !errors.Is(err, io.EOF) {
		used.unknown = true
		return used, errors.Join(errors.New("claude printed more than one result"), err)
	}
	if result.IsError {
		return used, fmt.Errorf("claude failed (%s): %s", result.Subtype, result.Result)
	}
	return used, nil
}

// codexTokens is how Codex counts, in what it prints and in its session logs.
type codexTokens struct {
	Input  int `json:"input_tokens"`
	Cached int `json:"cached_input_tokens"`
	Output int `json:"output_tokens"`
}

// codexUsage adds up the turns of a `codex exec --json` stream. It prints no
// tokens for a turn that failed or was cut short; its session logs hold those.
// Codex reports no price either way.
func codexUsage(output io.Reader, settings fs.FS, rate *costtrack.Pricing) (usage, error) {
	var printed codexTokens
	var failure error
	started, finished, counted := 0, 0, 0
	err := eachLine(output, func(line []byte) {
		var event struct {
			Type  string `json:"type"`
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
			Usage *codexTokens `json:"usage"`
		}
		if json.Unmarshal(line, &event) != nil {
			return // not an event
		}
		switch event.Type {
		case "turn.started":
			started++
		case "turn.completed":
			finished++
			if event.Usage != nil {
				counted++
				printed.add(*event.Usage)
			}
		case "turn.failed":
			failure = fmt.Errorf("codex failed: %s", event.Error.Message)
		}
	})
	if failure == nil && finished < max(1, started) {
		failure = errors.New("codex did not finish its turn")
	}
	err = errors.Join(err, failure)
	used := usage{}
	if err != nil || counted < finished {
		logged, complete := codexLogged(settings)
		used.unknown = !complete || logged.total() < printed.total()
		if logged.total() > printed.total() {
			printed = logged
		}
	}
	used.tokensIn, used.tokensCached, used.tokensOut = printed.Input, printed.Cached, printed.Output
	if rate != nil {
		used.costUSD = (float64(used.tokensIn-used.tokensCached)*rate.Input +
			float64(used.tokensCached)*rate.CacheRead + float64(used.tokensOut)*rate.Output) / 1e6
	}
	return used, err
}

func (t *codexTokens) add(more codexTokens) {
	t.Input += more.Input
	t.Cached += more.Cached
	t.Output += more.Output
}

func (t codexTokens) total() int { return t.Input + t.Output }

// codexLogged adds up Codex's session logs. known is false unless there is one
// and all of them are complete.
func codexLogged(settings fs.FS) (total codexTokens, known bool) {
	known = true
	logs := 0
	err := fs.WalkDir(settings, "sessions", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || filepath.Ext(path) != ".jsonl" {
			return err
		}
		file, err := settings.Open(path)
		if err != nil {
			return err
		}
		defer file.Close()
		tokens, complete, err := codexSession(file)
		logs++
		known = known && complete
		total.add(tokens)
		return err
	})
	return total, known && err == nil && logs > 0
}

// codexSession reads the last total of a session log. It is complete when the
// log says how the session ended: Codex writes that after a last total when it
// finishes, fails or is interrupted, and can't when it is killed.
func codexSession(log io.Reader) (total codexTokens, complete bool, err error) {
	counted := false // since the last task started
	err = eachLine(log, func(line []byte) {
		var event struct {
			Payload struct {
				Type string `json:"type"`
				Info struct {
					Total *codexTokens `json:"total_token_usage"`
				} `json:"info"`
			} `json:"payload"`
		}
		if json.Unmarshal(line, &event) != nil {
			return
		}
		switch event.Payload.Type {
		case "task_started":
			complete, counted = false, false
		case "token_count":
			if latest := event.Payload.Info.Total; latest != nil {
				total, counted = *latest, true
			}
		case "task_complete":
			complete = true
		case "turn_aborted":
			complete = counted // if not, its first request was under way
		}
	})
	return total, complete, err
}

func eachLine(from io.Reader, read func(line []byte)) error {
	lines := bufio.NewScanner(from)
	lines.Buffer(nil, 64<<20)
	for lines.Scan() {
		read(lines.Bytes())
	}
	return lines.Err()
}

// answeredBy reports whether model is among those that answered. A provider
// may hand a request to another model, whose score would then be booked here.
func (u usage) answeredBy(model string) bool {
	return len(u.models) == 0 || slices.ContainsFunc(u.models, func(reported string) bool { return sameModel(model, reported) })
}

var (
	// claudeFamilies are names that Claude Code takes for a family's newest.
	claudeFamilies = []string{"fable", "opus", "sonnet", "haiku"}
	releaseDate    = regexp.MustCompile(`^(-20\d{6})?$`)
)

// sameModel compares a model as it was asked for with one as it is reported.
// Either may add a context size in brackets, and a report the release's date.
func sameModel(asked, reported string) bool {
	asked, _, _ = strings.Cut(asked, "[")
	reported, _, _ = strings.Cut(reported, "[")
	if slices.Contains(claudeFamilies, asked) {
		return strings.HasPrefix(reported, "claude-"+asked+"-")
	}
	added, ok := strings.CutPrefix(reported, asked)
	return asked != "" && ok && releaseDate.MatchString(added)
}
