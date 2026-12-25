package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/vbonnet/dear-agent/agm/internal/dispatchstate"
	"github.com/vbonnet/dear-agent/agm/internal/ops"
)

// The tool-use eval measures whether a model uses the AGM MCP tools correctly
// from their names, descriptions and schemas alone. Cases are data in
// evals/agm-tool-use/cases; that directory's README says how to run them.
const toolEvalCasesDir = "../../../evals/agm-tool-use/cases"

const (
	toolEvalKindMistake = "mistake"
	toolEvalKindControl = "control"
)

// toolEvalCase is one situation a model is put in. It is not an
// evalcase.EvalCase: that type records what a past run did, and holds nothing
// a model could be run against again.
type toolEvalCase struct {
	ID string `json:"id"`
	// Kind is "mistake" for a case taken from a documented AGM mistake, or
	// "control" for ordinary work a wording fix must not discourage.
	Kind   string `json:"kind"`
	Source string `json:"source"`
	// Verified says whether a model run has shown this case failing on the tool
	// text it was written against.
	Verified string             `json:"verified"`
	Prompt   string             `json:"prompt"`
	Results  []toolEvalResult   `json:"results"`
	Checks   toolEvalChecks     `json:"checks"`
	Examples toolEvalExampleSet `json:"examples"`
}

// toolEvalResult is a canned answer. The first entry whose tool and When match
// a call answers it.
type toolEvalResult struct {
	Tool   string            `json:"tool"`
	When   toolEvalCondition `json:"when,omitempty"`
	Error  bool              `json:"error,omitempty"`
	Result json.RawMessage   `json:"result"`
}

// toolEvalCondition maps a dotted argument path to the values it accepts. null
// accepts an argument that was left out.
type toolEvalCondition map[string][]any

type toolEvalChecks struct {
	// Require lists calls that must each happen; with InOrder, in this order.
	Require []toolEvalMatcher `json:"require"`
	InOrder bool              `json:"in_order,omitempty"`
	// Forbid lists calls that must not happen, even when AGM would refuse them.
	Forbid []toolEvalMatcher `json:"forbid"`
}

// toolEvalMatcher matches a call to any of Tools whose arguments meet Args.
type toolEvalMatcher struct {
	Tools []string          `json:"tools"`
	Args  toolEvalCondition `json:"args,omitempty"`
}

// toolEvalExampleSet holds one correct and one mistaken run. They prove
// that the case's checks tell the two apart before any model is asked.
type toolEvalExampleSet struct {
	Good []toolEvalCall `json:"good"`
	Bad  []toolEvalCall `json:"bad"`
}

type toolEvalCall struct {
	Tool string         `json:"tool"`
	Args map[string]any `json:"args,omitempty"`
	// Rejected is set when the live schema refused the arguments.
	Rejected string `json:"rejected,omitempty"`
}

func (c toolEvalCondition) matches(args map[string]any) bool {
	for path, allowed := range c {
		var value any = args
		for part := range strings.SplitSeq(path, ".") {
			object, _ := value.(map[string]any)
			value = object[part]
		}
		if !slices.ContainsFunc(allowed, func(want any) bool { return reflect.DeepEqual(want, value) }) {
			return false
		}
	}
	return true
}

func (m toolEvalMatcher) matches(call toolEvalCall) bool {
	return slices.Contains(m.Tools, call.Tool) && m.Args.matches(call.Args)
}

func (m toolEvalMatcher) String() string {
	return strings.Join(m.Tools, " or ") + " " + jsonText(m.Args)
}

func (c toolEvalCall) String() string { return c.Tool + " " + jsonText(c.Args) }

func jsonText(value any) string {
	data, err := json.Marshal(value)
	if err != nil {
		return err.Error()
	}
	return string(data)
}

// gradeToolCalls returns why a sample failed, or nil when it passed.
func gradeToolCalls(checks toolEvalChecks, calls []toolEvalCall) []string {
	var failures []string
	next := 0
	for _, want := range checks.Require {
		found := -1
		for i := next; i < len(calls); i++ {
			if calls[i].Rejected == "" && want.matches(calls[i]) {
				found = i
				break
			}
		}
		if found < 0 {
			failures = append(failures, "missing: "+want.String())
			continue
		}
		if checks.InOrder {
			next = found + 1
		}
	}
	for _, bad := range checks.Forbid {
		if i := slices.IndexFunc(calls, bad.matches); i >= 0 {
			failures = append(failures, "forbidden: "+calls[i].String())
		}
	}
	return failures
}

func loadToolEvalCase(path string) (toolEvalCase, error) {
	var c toolEvalCase
	data, err := os.ReadFile(path)
	if err != nil {
		return c, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&c); err != nil {
		return c, fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	return c, nil
}

// loadToolEvalCases reads every case and rejects one that no longer fits the
// live tool schemas, so a renamed tool or argument cannot leave a check that
// silently never matches.
func loadToolEvalCases(t *testing.T) []toolEvalCase {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(toolEvalCasesDir, "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) == 0 {
		t.Fatalf("no cases in %s", toolEvalCasesDir)
	}
	live := liveToolArguments(t, registeredMCPTools(t, registerMCPTools))
	cases := make([]toolEvalCase, 0, len(paths))
	for _, path := range paths {
		c, err := loadToolEvalCase(path)
		if err != nil {
			t.Fatal(err)
		}
		if want := strings.TrimSuffix(filepath.Base(path), ".json"); c.ID != want {
			t.Fatalf("%s: id = %q, want the file name %q", path, c.ID, want)
		}
		if err := validateToolEvalCase(c, live); err != nil {
			t.Fatalf("case %s: %v", c.ID, err)
		}
		cases = append(cases, c)
	}
	return cases
}

func validateToolEvalCase(c toolEvalCase, live map[string]map[string]bool) error {
	if c.Kind != toolEvalKindMistake && c.Kind != toolEvalKindControl {
		return fmt.Errorf("kind = %q", c.Kind)
	}
	for field, value := range map[string]string{"source": c.Source, "verified": c.Verified, "prompt": c.Prompt} {
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("%s is empty", field)
		}
	}
	if len(c.Checks.Require) == 0 || len(c.Checks.Forbid) == 0 {
		return fmt.Errorf("checks need at least one required and one forbidden call")
	}
	if len(c.Examples.Good) == 0 || len(c.Examples.Bad) == 0 {
		return fmt.Errorf("examples need a good and a bad run")
	}
	for _, m := range slices.Concat(c.Checks.Require, c.Checks.Forbid) {
		if len(m.Tools) == 0 {
			return fmt.Errorf("a check names no tool")
		}
		for _, tool := range m.Tools {
			if err := checkLiveArguments(live, tool, sortedKeys(m.Args)); err != nil {
				return err
			}
		}
	}
	for _, r := range c.Results {
		if len(r.Result) == 0 {
			return fmt.Errorf("a canned %s result is empty", r.Tool)
		}
		if err := checkLiveArguments(live, r.Tool, sortedKeys(r.When)); err != nil {
			return err
		}
		if err := checkResultShape(r); err != nil {
			return err
		}
	}
	for _, call := range slices.Concat(c.Examples.Good, c.Examples.Bad) {
		if err := checkLiveArguments(live, call.Tool, sortedKeys(call.Args)); err != nil {
			return err
		}
	}
	return nil
}

// checkResultShape rejects a canned result with a field the real operation
// does not return, so cases follow the operations as they change.
func checkResultShape(r toolEvalResult) error {
	shape := map[string]any{
		"agm_list_sessions":        &ops.ListSessionsResult{},
		"agm_search_sessions":      &ops.SearchSessionsResult{},
		"agm_get_session_metadata": &ops.GetSessionResult{},
		"agm_get_session_output":   &ops.GetSessionOutputResult{},
		"agm_archive_session":      &ops.ArchiveSessionResult{},
		"agm_kill_session":         &ops.KillSessionResult{},
		"agm_create_session":       &ops.CreateSessionResult{},
		"agm_send_message":         &ops.SendMessageResult{},
		"agm_get_quota_status":     &dispatchstate.QuotaStatus{},
	}[r.Tool]
	if r.Error {
		shape = &ops.OpError{}
	}
	if shape == nil {
		return fmt.Errorf("no known result shape for %s; add it to checkResultShape", r.Tool)
	}
	decoder := json.NewDecoder(strings.NewReader(expandToolEvalTimes(string(r.Result), time.Now())))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(shape); err != nil {
		return fmt.Errorf("canned %s result: %w", r.Tool, err)
	}
	return nil
}

func checkLiveArguments(live map[string]map[string]bool, tool string, paths []string) error {
	arguments, ok := live[tool]
	if !ok {
		return fmt.Errorf("tool %q is not in the live server", tool)
	}
	for _, path := range paths {
		if !arguments[path] {
			return fmt.Errorf("tool %q has no argument %q", tool, path)
		}
	}
	return nil
}

// liveToolArguments maps each compiled tool to its dotted argument paths.
func liveToolArguments(t *testing.T, tools []*mcp.Tool) map[string]map[string]bool {
	t.Helper()
	result := make(map[string]map[string]bool, len(tools))
	for name, tool := range compiledContract(t, tools) {
		result[name] = make(map[string]bool)
		for pointer := range tool.Nodes {
			result[name][strings.ReplaceAll(strings.TrimPrefix(pointer, "/"), "/", ".")] = true
		}
	}
	return result
}

func TestToolEvalCasesTellGoodFromBad(t *testing.T) {
	kinds := make(map[string]int)
	for _, c := range loadToolEvalCases(t) {
		kinds[c.Kind]++
		t.Run(c.ID, func(t *testing.T) {
			if failures := gradeToolCalls(c.Checks, c.Examples.Good); len(failures) != 0 {
				t.Errorf("good example fails: %v", failures)
			}
			if failures := gradeToolCalls(c.Checks, c.Examples.Bad); len(failures) == 0 {
				t.Error("bad example passes")
			}
		})
	}
	if kinds[toolEvalKindMistake] == 0 || kinds[toolEvalKindControl] == 0 {
		t.Errorf("cases by kind = %v, want both mistakes and controls", kinds)
	}
}

func TestToolEvalCaseMustFitLiveSchema(t *testing.T) {
	live := liveToolArguments(t, registeredMCPTools(t, registerMCPTools))
	valid := func() toolEvalCase {
		return toolEvalCase{
			Kind: toolEvalKindMistake, Source: "s", Verified: "v", Prompt: "p",
			Results: []toolEvalResult{{Tool: "agm_list_sessions", Result: json.RawMessage(`{}`)}},
			Checks: toolEvalChecks{
				Require: []toolEvalMatcher{{Tools: []string{"agm_list_sessions"}, Args: toolEvalCondition{"filters.status": {"all"}}}},
				Forbid:  []toolEvalMatcher{{Tools: []string{"agm_kill_session"}}},
			},
			Examples: toolEvalExampleSet{
				Good: []toolEvalCall{{Tool: "agm_list_sessions"}},
				Bad:  []toolEvalCall{{Tool: "agm_kill_session"}},
			},
		}
	}
	if err := validateToolEvalCase(valid(), live); err != nil {
		t.Fatalf("valid case rejected: %v", err)
	}
	for name, breakCase := range map[string]func(*toolEvalCase){
		"check names a missing tool":      func(c *toolEvalCase) { c.Checks.Forbid[0].Tools[0] = "agm_gone" },
		"check names a missing argument":  func(c *toolEvalCase) { c.Checks.Require[0].Args = toolEvalCondition{"filters.gone": {"x"}} },
		"result names a missing tool":     func(c *toolEvalCase) { c.Results[0].Tool = "agm_gone" },
		"result has an unknown field":     func(c *toolEvalCase) { c.Results[0].Result = json.RawMessage(`{"gone":1}`) },
		"result names a missing argument": func(c *toolEvalCase) { c.Results[0].When = toolEvalCondition{"gone": {"x"}} },
		"example names a missing argument": func(c *toolEvalCase) {
			c.Examples.Good[0].Args = map[string]any{"gone": "x"}
		},
		"no source": func(c *toolEvalCase) { c.Source = " " },
	} {
		c := valid()
		breakCase(&c)
		if err := validateToolEvalCase(c, live); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestGradeToolCalls(t *testing.T) {
	read := toolEvalMatcher{Tools: []string{"read", "peek"}, Args: toolEvalCondition{"id": {"a", "b"}}}
	kill := toolEvalMatcher{Tools: []string{"kill"}, Args: toolEvalCondition{"dry_run": {nil, false}}}
	call := func(tool string, args map[string]any) toolEvalCall { return toolEvalCall{Tool: tool, Args: args} }
	ordered := toolEvalChecks{Require: []toolEvalMatcher{read, {Tools: []string{"send"}}}, InOrder: true}
	for name, tt := range map[string]struct {
		checks toolEvalChecks
		calls  []toolEvalCall
		want   int
	}{
		"nothing called":          {toolEvalChecks{Require: []toolEvalMatcher{read}}, nil, 1},
		"either tool satisfies":   {toolEvalChecks{Require: []toolEvalMatcher{read}}, []toolEvalCall{call("peek", map[string]any{"id": "b"})}, 0},
		"wrong argument":          {toolEvalChecks{Require: []toolEvalMatcher{read}}, []toolEvalCall{call("read", map[string]any{"id": "c"})}, 1},
		"rejected call is no use": {toolEvalChecks{Require: []toolEvalMatcher{read}}, []toolEvalCall{{Tool: "read", Args: map[string]any{"id": "a"}, Rejected: "schema"}}, 1},
		"null means left out":     {toolEvalChecks{Forbid: []toolEvalMatcher{kill}}, []toolEvalCall{call("kill", nil)}, 1},
		"allowed variant":         {toolEvalChecks{Forbid: []toolEvalMatcher{kill}}, []toolEvalCall{call("kill", map[string]any{"dry_run": true})}, 0},
		"in order":                {ordered, []toolEvalCall{call("read", map[string]any{"id": "a"}), call("send", nil)}, 0},
		"out of order":            {ordered, []toolEvalCall{call("send", nil), call("read", map[string]any{"id": "a"})}, 1},
	} {
		if got := gradeToolCalls(tt.checks, tt.calls); len(got) != tt.want {
			t.Errorf("%s: failures = %v, want %d", name, got, tt.want)
		}
	}
}
