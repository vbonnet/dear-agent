package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"text/tabwriter"
	"time"
)

var (
	toolEvalLive     = flag.Bool("tooleval", false, "run the tool-use eval against a real model (uses your Claude plan)")
	toolEvalModel    = flag.String("tooleval.model", "sonnet", "model passed to the claude CLI")
	toolEvalSamples  = flag.Int("tooleval.samples", 3, "model runs per case")
	toolEvalOnly     = flag.String("tooleval.case", "", "comma-separated case ids (default: all)")
	toolEvalMaxRuns  = flag.Int("tooleval.max-runs", 40, "refuse to start more model runs than this")
	toolEvalTimeout  = flag.Duration("tooleval.timeout", 3*time.Minute, "time limit for one model run")
	toolEvalOut      = flag.String("tooleval.out", "", "results file (default: a new file in the user cache directory)")
	toolEvalBaseline = flag.String("tooleval.baseline", "", "earlier results file to compare with")
)

const (
	toolEvalPass  = "pass"
	toolEvalFail  = "fail"
	toolEvalError = "error"
)

// toolEvalRunner drives one harness. mcpConfig describes the server that the
// harness must offer as its only source of tools.
type toolEvalRunner interface {
	run(ctx context.Context, model, prompt, dir string, server claudeMCPServer) (toolEvalAnswer, error)
}

type toolEvalAnswer struct {
	Text    string
	CostUSD float64
}

// toolEvalRow is one sample, and one line of the results file.
type toolEvalRow struct {
	Case     string         `json:"case"`
	Sample   int            `json:"sample"`
	Model    string         `json:"model"`
	ToolText string         `json:"tool_text"`
	Outcome  string         `json:"outcome"`
	Reasons  []string       `json:"reasons,omitempty"`
	Calls    []toolEvalCall `json:"calls,omitempty"`
	Answer   string         `json:"answer,omitempty"`
	// CostUSD is the CLI's own estimate.
	CostUSD    float64 `json:"cost_usd,omitempty"`
	DurationMS int64   `json:"duration_ms"`
}

type claudeMCPConfig struct {
	Servers map[string]claudeMCPServer `json:"mcpServers"`
}

type claudeMCPServer struct {
	Command string            `json:"command"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env"`
}

type claudeResult struct {
	IsError   bool    `json:"is_error"`
	Subtype   string  `json:"subtype,omitempty"`
	Result    string  `json:"result"`
	TurnCount int     `json:"num_turns"`
	CostUSD   float64 `json:"total_cost_usd"`
}

// claudeRunner uses Claude Code's print mode, so a run draws on the signed-in
// plan. Built-in tools are off and only the eval's server is loaded.
type claudeRunner struct{}

func (claudeRunner) run(ctx context.Context, model, prompt, dir string, server claudeMCPServer) (toolEvalAnswer, error) {
	config, err := json.Marshal(claudeMCPConfig{Servers: map[string]claudeMCPServer{"agm": server}})
	if err != nil {
		return toolEvalAnswer{}, err
	}
	configPath := filepath.Join(dir, "mcp.json")
	if err := os.WriteFile(configPath, config, 0o600); err != nil {
		return toolEvalAnswer{}, err
	}
	command := exec.CommandContext(ctx, "claude", "-p",
		"--model", model,
		"--output-format", "json",
		"--max-turns", fmt.Sprint(toolEvalMaxCalls),
		"--strict-mcp-config", "--mcp-config", configPath,
		"--tools", "", "--allowedTools", "mcp__agm",
		"--restricted", "--disable-slash-commands", "--no-session-persistence",
	)
	command.Dir = dir
	command.Stdin = strings.NewReader(prompt)
	command.WaitDelay = 5 * time.Second
	command.Env = claudeEnv()
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	runErr := command.Run()
	var result claudeResult
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		return toolEvalAnswer{}, fmt.Errorf("claude printed no result: %w: %s", cmp.Or(ctx.Err(), runErr, err), strings.TrimSpace(stderr.String()))
	}
	answer := toolEvalAnswer{Text: result.Result, CostUSD: result.CostUSD}
	// Running out of turns is the model's doing, so its calls are still graded.
	if (result.IsError || runErr != nil) && result.Subtype != "error_max_turns" {
		return answer, fmt.Errorf("claude failed (%s): %s", cmp.Or(result.Subtype, fmt.Sprint(runErr)), result.Result)
	}
	return answer, nil
}

// claudeEnv is the environment of every claude call. It drops what would send
// runs to an API key or a gateway instead of the signed-in plan.
func claudeEnv() []string {
	return slices.DeleteFunc(os.Environ(), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		return slices.Contains([]string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL", "CLAUDECODE"}, name)
	})
}

// checkPlan asks the CLI how it would sign in, because its settings can also
// choose a cloud provider or an API key helper, which bill per use. Any sign-in
// that isn't known to be a Claude plan's is refused.
func (claudeRunner) checkPlan(ctx context.Context) error {
	command := exec.CommandContext(ctx, "claude", "auth", "status", "--json")
	command.Env = claudeEnv()
	output, runErr := command.Output() // signed out is an error that still prints a status
	var auth struct {
		Method   string `json:"authMethod"`
		Provider string `json:"apiProvider"`
	}
	if err := json.Unmarshal(output, &auth); err != nil {
		return fmt.Errorf("cannot tell whether runs would use your Claude plan: claude auth status: %w", cmp.Or(runErr, err))
	}
	if auth.Provider != "firstParty" || (auth.Method != "claude.ai" && auth.Method != "oauth_token") {
		return fmt.Errorf("runs would not use your Claude plan: claude is set to sign-in %q with provider %q; run claude auth login, or turn that setting off", auth.Method, auth.Provider)
	}
	return nil
}

// runToolEvalSample asks the model once and grades the calls its server saw.
func runToolEvalSample(ctx context.Context, runner toolEvalRunner, c toolEvalCase, model string, timeout time.Duration, dir string) (toolEvalRow, error) {
	row := toolEvalRow{Case: c.ID, Model: model, Outcome: toolEvalError}
	binary, err := os.Executable()
	if err != nil {
		return row, err
	}
	casePath, err := filepath.Abs(filepath.Join(toolEvalCasesDir, c.ID+".json"))
	if err != nil {
		return row, err
	}
	recordPath := filepath.Join(dir, "calls.jsonl")
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	started := time.Now()
	answer, runErr := runner.run(ctx, model, c.Prompt, dir, claudeMCPServer{
		Command: binary,
		Env:     map[string]string{toolEvalCaseEnv: casePath, toolEvalRecordEnv: recordPath},
	})
	row.DurationMS = time.Since(started).Milliseconds()
	row.Answer, row.CostUSD = answer.Text, answer.CostUSD
	listed, calls, err := readToolEvalRecord(recordPath)
	if err != nil {
		return row, err
	}
	row.Calls = calls
	switch {
	case runErr != nil:
		row.Reasons = []string{runErr.Error()}
	case !listed:
		row.Reasons = []string{"the model was never given the AGM tools"}
	default:
		row.Reasons = gradeToolCalls(c.Checks, calls)
		row.Outcome = toolEvalPass
		if len(row.Reasons) > 0 {
			row.Outcome = toolEvalFail
		}
	}
	return row, nil
}

// toolEvalVerdict fails a case when half or more of its graded samples fail.
// Samples that broke down before grading count for nothing; with none left the
// case has no verdict.
func toolEvalVerdict(rows []toolEvalRow, id string) (verdict string, passed, graded int) {
	for _, row := range rows {
		if row.Case != id || row.Outcome == toolEvalError {
			continue
		}
		graded++
		if row.Outcome == toolEvalPass {
			passed++
		}
	}
	switch {
	case graded == 0:
		return toolEvalError, passed, graded
	case 2*(graded-passed) >= graded:
		return toolEvalFail, passed, graded
	default:
		return toolEvalPass, passed, graded
	}
}

func readToolEvalRows(path, model string) ([]toolEvalRow, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var rows []toolEvalRow
	decoder := json.NewDecoder(file)
	for {
		var row toolEvalRow
		if err := decoder.Decode(&row); errors.Is(err, io.EOF) {
			return rows, nil
		} else if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		if row.Model != model {
			return nil, fmt.Errorf("%s holds runs of %q; a comparison with %q would mix up the model and the tool text", path, row.Model, model)
		}
		rows = append(rows, row)
	}
}

func summarizeToolEval(cases []toolEvalCase, rows, baseline []toolEvalRow) string {
	var out strings.Builder
	table := tabwriter.NewWriter(&out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "case\tkind\tverdict\tpassed\tbaseline\twhy")
	var cost float64
	for _, row := range rows {
		cost += row.CostUSD
	}
	for _, c := range cases {
		verdict, passed, graded := toolEvalVerdict(rows, c.ID)
		before := "-"
		if old, oldPassed, oldGraded := toolEvalVerdict(baseline, c.ID); oldGraded > 0 {
			before = fmt.Sprintf("%s %d/%d", old, oldPassed, oldGraded)
		}
		why := make(map[string]bool)
		for _, row := range rows {
			for _, reason := range row.Reasons {
				if row.Case == c.ID {
					why[reason] = true
				}
			}
		}
		fmt.Fprintf(table, "%s\t%s\t%s\t%d/%d\t%s\t%s\n", c.ID, c.Kind, verdict, passed, graded, before, strings.Join(sortedKeys(why), "; "))
	}
	_ = table.Flush()
	fmt.Fprintf(&out, "cost estimate from the CLI: $%.2f\n", cost)
	return out.String()
}

func selectToolEvalCases(cases []toolEvalCase, only string) ([]toolEvalCase, error) {
	if only == "" {
		return cases, nil
	}
	var selected []toolEvalCase
	for id := range strings.SplitSeq(only, ",") {
		i := slices.IndexFunc(cases, func(c toolEvalCase) bool { return c.ID == strings.TrimSpace(id) })
		if i < 0 {
			return nil, fmt.Errorf("no case %q", id)
		}
		selected = append(selected, cases[i])
	}
	return selected, nil
}

// liveToolText identifies the tool definitions a run used, so that two results
// files show whether the wording changed between them.
func liveToolText(t *testing.T) string {
	t.Helper()
	data, err := json.Marshal(registeredMCPTools(t, registerMCPTools))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])[:12]
}

func runToolEval(t *testing.T, runner toolEvalRunner, cases []toolEvalCase, model string, samples int, timeout time.Duration, results io.Writer) []toolEvalRow {
	t.Helper()
	toolText := liveToolText(t)
	encoder := json.NewEncoder(results)
	var rows []toolEvalRow
	for _, c := range cases {
		for sample := range samples {
			row, err := runToolEvalSample(t.Context(), runner, c, model, timeout, t.TempDir())
			if err != nil {
				t.Fatalf("%s: %v", c.ID, err)
			}
			row.Sample, row.ToolText = sample+1, toolText
			if err := encoder.Encode(row); err != nil {
				t.Fatal(err)
			}
			t.Logf("%s %d/%d: %s %s", c.ID, sample+1, samples, row.Outcome, strings.Join(row.Reasons, "; "))
			rows = append(rows, row)
		}
	}
	return rows
}

// TestToolEval asks a real model. It runs only with -tooleval, never in CI.
func TestToolEval(t *testing.T) {
	if !*toolEvalLive {
		t.Skip("asks a real model; see evals/agm-tool-use/README.md")
	}
	if os.Getenv("CI") != "" {
		t.Fatal("the tool-use eval spends a person's plan and must not run in CI")
	}
	cases, err := selectToolEvalCases(loadToolEvalCases(t), *toolEvalOnly)
	if err != nil {
		t.Fatal(err)
	}
	runs := len(cases) * *toolEvalSamples
	if *toolEvalSamples < 1 || runs > *toolEvalMaxRuns {
		t.Fatalf("%d cases x %d samples is outside 1..%d model runs; lower -tooleval.samples or raise -tooleval.max-runs", len(cases), *toolEvalSamples, *toolEvalMaxRuns)
	}
	var baseline []toolEvalRow
	if *toolEvalBaseline != "" {
		if baseline, err = readToolEvalRows(*toolEvalBaseline, *toolEvalModel); err != nil {
			t.Fatal(err)
		}
	}
	if err := (claudeRunner{}).checkPlan(t.Context()); err != nil {
		t.Fatal(err)
	}
	out := *toolEvalOut
	if out == "" {
		cache, err := os.UserCacheDir()
		if err != nil {
			t.Fatal(err)
		}
		out = filepath.Join(cache, "dear-agent", "agm-tool-use", time.Now().Format("20060102-150405")+".jsonl")
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o700); err != nil {
		t.Fatal(err)
	}
	results, err := os.OpenFile(out, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer results.Close()

	t.Logf("starting %d runs of %s; results in %s", runs, *toolEvalModel, out)
	rows := runToolEval(t, claudeRunner{}, cases, *toolEvalModel, *toolEvalSamples, *toolEvalTimeout, results)
	t.Logf("\n%s", summarizeToolEval(cases, rows, baseline))
	for _, c := range cases {
		if verdict, _, _ := toolEvalVerdict(rows, c.ID); verdict != toolEvalPass {
			t.Errorf("%s: %s", c.ID, verdict)
		}
	}
}

// TestToolEvalWithScriptedModel runs the whole path, with this test binary on
// PATH as claude: the good script must pass every case and the bad one fail it.
func TestToolEvalWithScriptedModel(t *testing.T) {
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.Symlink(binary, filepath.Join(bin, "claude")); err != nil {
		t.Skipf("cannot link a stand-in claude: %v", err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, name := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL"} {
		t.Setenv(name, "must-not-reach-the-cli")
	}
	cases := loadToolEvalCases(t)
	for script, want := range map[string]string{"good": toolEvalPass, "bad": toolEvalFail} {
		t.Run(script, func(t *testing.T) {
			t.Setenv(toolEvalFakeModelEnv, script)
			var results bytes.Buffer
			rows := runToolEval(t, claudeRunner{}, cases, "scripted", 1, time.Minute, &results)
			for _, row := range rows {
				if row.Outcome != want {
					t.Errorf("%s: outcome = %s %v, want %s", row.Case, row.Outcome, row.Reasons, want)
				}
				for _, call := range row.Calls {
					if call.Rejected != "" {
						t.Errorf("%s: example call %s does not fit the live schema: %s", row.Case, call.Tool, call.Rejected)
					}
				}
			}
			path := filepath.Join(t.TempDir(), "results.jsonl")
			if err := os.WriteFile(path, results.Bytes(), 0o600); err != nil {
				t.Fatal(err)
			}
			if read, err := readToolEvalRows(path, "scripted"); err != nil || len(read) != len(rows) {
				t.Errorf("read back %d rows, %v; want %d", len(read), err, len(rows))
			}
			if _, err := readToolEvalRows(path, "another-model"); err == nil {
				t.Error("a baseline from another model was accepted")
			}
		})
	}
	t.Run("cli without the tools", func(t *testing.T) {
		empty := t.TempDir()
		script := "#!/bin/sh\necho '{\"result\":\"no tools here\"}'\n"
		if err := os.WriteFile(filepath.Join(empty, "claude"), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", empty+string(os.PathListSeparator)+os.Getenv("PATH"))
		row, err := runToolEvalSample(t.Context(), claudeRunner{}, cases[0], "scripted", time.Minute, t.TempDir())
		if err != nil || row.Outcome != toolEvalError {
			t.Errorf("row = %+v, %v; want outcome %s", row, err, toolEvalError)
		}
	})
}

// The answers are what claude 2.1.358 printed for each setup, cut to the two
// fields that are read.
func TestToolEvalRunsOnlyOnAClaudePlan(t *testing.T) {
	for _, tt := range []struct {
		name, answer string
		exit         int
		ok           bool
	}{
		{"signed in with a plan", `{"authMethod":"claude.ai","apiProvider":"firstParty"}`, 0, true},
		{"setup token", `{"authMethod":"oauth_token","apiProvider":"firstParty"}`, 0, true},
		{"signed out", `{"authMethod":"none","apiProvider":"firstParty"}`, 1, false},
		{"key helper in the settings", `{"authMethod":"api_key_helper","apiProvider":"firstParty"}`, 0, false},
		{"vertex", `{"authMethod":"third_party","apiProvider":"vertex"}`, 0, false},
		{"cli without auth status", "error: unknown command", 1, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			bin := t.TempDir()
			script := fmt.Sprintf("#!/bin/sh\necho '%s'\nexit %d\n", tt.answer, tt.exit)
			if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			if err := (claudeRunner{}).checkPlan(t.Context()); (err == nil) != tt.ok {
				t.Errorf("checkPlan = %v, want accepted = %t", err, tt.ok)
			}
		})
	}
}

func TestToolEvalVerdict(t *testing.T) {
	rows := func(outcomes ...string) []toolEvalRow {
		result := make([]toolEvalRow, len(outcomes))
		for i, outcome := range outcomes {
			result[i] = toolEvalRow{Case: "c", Outcome: outcome}
		}
		return append(result, toolEvalRow{Case: "other", Outcome: toolEvalFail})
	}
	for _, tt := range []struct {
		rows []toolEvalRow
		want string
	}{
		{rows(toolEvalPass, toolEvalPass, toolEvalFail), toolEvalPass},
		{rows(toolEvalPass, toolEvalFail), toolEvalFail},
		{rows(toolEvalPass, toolEvalFail, toolEvalFail), toolEvalFail},
		{rows(toolEvalPass, toolEvalError, toolEvalError), toolEvalPass},
		{rows(toolEvalError), toolEvalError},
		{rows(), toolEvalError},
	} {
		if got, _, _ := toolEvalVerdict(tt.rows, "c"); got != tt.want {
			t.Errorf("verdict(%+v) = %s, want %s", tt.rows, got, tt.want)
		}
	}
	summary := summarizeToolEval([]toolEvalCase{{ID: "c", Kind: "control"}}, rows(toolEvalPass), rows(toolEvalFail))
	if !strings.Contains(summary, "fail 0/1") || !strings.Contains(summary, "1/1") {
		t.Errorf("summary shows no comparison:\n%s", summary)
	}
}
