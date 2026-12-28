package reqcoverage

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"

	messages "github.com/cucumber/messages/go/v21"
)

// Godog identifies a scenario by its declaration line and an expanded
// outline by its data row. Only rows carrying a credited tag need proof.
func (r *Report) requireCases(path string, sc *messages.Scenario, named []string) {
	tagged := func(tags []*messages.Tag) bool {
		return slices.ContainsFunc(tags, func(t *messages.Tag) bool {
			return slices.Contains(named, strings.TrimPrefix(t.Name, "@"))
		})
	}
	steps := make([]string, len(sc.Steps))
	for i, step := range sc.Steps {
		steps[i] = fmt.Sprintf("%s:%d", path, step.Location.Line)
	}
	if len(sc.Examples) == 0 {
		r.cases[fmt.Sprintf("%s:%d", path, sc.Location.Line)] = steps
		return
	}
	all := tagged(sc.Tags)
	for _, ex := range sc.Examples {
		if all || tagged(ex.Tags) {
			for _, row := range ex.TableBody {
				r.cases[fmt.Sprintf("%s:%d", path, row.Location.Line)] = steps
			}
		}
	}
}

type runnerEvent struct {
	Event, Location, Source, Status string
	Definition                      string `json:"definition_id"`
}

func (e runnerEvent) ran() bool { return e.Status == "passed" || e.Status == "failed" }

func (e runnerEvent) resolvedStep() bool { return e.ran() || e.Status == "skipped" }

// VerifyRunner checks one Godog events stream against the source bytes and
// tagged cases seen by CheckProject. An assertion failure is valid TDD evidence.
// Neither a suite exit code nor a file with matching tags proves step binding.
func (r Report) VerifyRunner(projectDir string) error {
	if !r.Passed() || len(r.cases) == 0 {
		return errors.New("no complete static coverage to verify")
	}
	projectDir, err := filepath.Abs(projectDir)
	if err != nil {
		return fmt.Errorf("resolve runner directory: %w", err)
	}
	data, err := readBounded(filepath.Join(projectDir, ".bddcoverage.ndjson"))
	if err != nil {
		return err
	}
	r.sources, r.cases = canonicalSources(r.sources), canonicalCases(r.cases)
	dec := json.NewDecoder(bytes.NewReader(data))
	var first runnerEvent
	if err := dec.Decode(&first); err != nil || first.Event != "TestRunStarted" {
		return errors.New("expected a Godog TestRunStarted event")
	}
	if err := r.verifyRun(dec, projectDir); err != nil {
		return err
	}
	if err := dec.Decode(new(runnerEvent)); !errors.Is(err, io.EOF) {
		return errors.New("unexpected data after Godog run")
	}
	for loc := range r.sources {
		return fmt.Errorf("runner did not discover feature %s", loc)
	}
	for loc := range r.cases {
		return fmt.Errorf("runner did not discover case %s", loc)
	}
	return nil
}

func (r Report) verifyRun(dec *json.Decoder, projectDir string) error {
	for {
		var e runnerEvent
		if err := dec.Decode(&e); err != nil {
			return fmt.Errorf("incomplete Godog run: %w", err)
		}
		loc := runnerLocation(projectDir, e.Location)
		switch e.Event {
		case "TestRunStarted":
			return errors.New("multiple Godog runs")
		case "TestSource":
			if digest, ok := r.sources[loc]; ok {
				if sha256.Sum256([]byte(e.Source)) != digest {
					return fmt.Errorf("%s changed since the runner read it", loc)
				}
				delete(r.sources, loc)
			}
		case "TestCaseStarted":
			if steps, ok := r.cases[loc]; ok {
				if err := verifyCase(dec, projectDir, loc, steps); err != nil {
					return err
				}
				delete(r.cases, loc)
			}
		case "TestRunFinished":
			return nil
		}
	}
}

func runnerLocation(dir, loc string) string {
	if !filepath.IsAbs(loc) {
		loc = filepath.Join(dir, loc)
	}
	return canonicalLocation(loc)
}

// canonicalLocation resolves symlinks in the file part of "path" or
// "path:line", so the gate and the runner agree on a file they reach by
// different names (on macOS, /var is a link to /private/var).
func canonicalLocation(loc string) string {
	path, line := loc, ""
	if i := strings.LastIndex(loc, ":"); i > 0 && isDigits(loc[i+1:]) {
		path, line = loc[:i], loc[i:]
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	return filepath.Clean(path) + line
}

func isDigits(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}

func canonicalSources(in map[string][sha256.Size]byte) map[string][sha256.Size]byte {
	out := make(map[string][sha256.Size]byte, len(in))
	for loc, digest := range in {
		out[canonicalLocation(loc)] = digest
	}
	return out
}

func canonicalCases(in map[string][]string) map[string][]string {
	out := make(map[string][]string, len(in))
	for loc, steps := range in {
		canon := make([]string, len(steps))
		for i, step := range steps {
			canon[i] = canonicalLocation(step)
		}
		out[canonicalLocation(loc)] = canon
	}
	return out
}

func verifyCase(dec *json.Decoder, dir, scenario string, steps []string) error {
	// A prior failure can skip a later step. Godog still resolves it and
	// emits StepDefinitionFound, including for Background steps.
	var bound string
	for {
		var e runnerEvent
		if err := dec.Decode(&e); err != nil {
			return fmt.Errorf("incomplete case %s: %w", scenario, err)
		}
		loc := runnerLocation(dir, e.Location)
		switch e.Event {
		case "StepDefinitionFound":
			if e.Definition != "" {
				bound = loc
			}
		case "TestStepFinished":
			if bound != loc || !e.resolvedStep() {
				return fmt.Errorf("unbound or unresolved step %s (%s)", loc, e.Status)
			}
			bound = ""
			if len(steps) > 0 && steps[0] == loc {
				steps = steps[1:]
			}
		case "TestCaseFinished":
			if loc != scenario || len(steps) != 0 || !e.ran() {
				return fmt.Errorf("incomplete runner evidence for %s", scenario)
			}
			return nil
		case "TestCaseStarted", "TestRunStarted", "TestRunFinished":
			return fmt.Errorf("incomplete case %s", scenario)
		}
	}
}
