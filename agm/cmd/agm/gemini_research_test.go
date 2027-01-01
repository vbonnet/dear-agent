package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/agm/internal/permissionparity/agygate"
)

func TestBuildGeminiResearchArgs(t *testing.T) {
	args := buildGeminiResearchArgs("what is RAG?", geminiResearchOptions{
		effort: "high", model: "gemini-x", timeout: 90 * time.Second,
		addDirs: []string{"/frames"},
	})
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"--dangerously-skip-permissions", "--disable-slash-commands",
		"--print-timeout 1m30s", "--effort high", "--model gemini-x", "--add-dir /frames", "-p",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("args %q missing %q", joined, want)
		}
	}
	// AGY takes the argument after a bare --print as the prompt.
	if slices.Contains(args, "--print") {
		t.Errorf("args %v would lose the flag after --print", args)
	}
	// The prompt must be the final argument (after -p), never interpreted as a flag.
	if args[len(args)-1] != "what is RAG?" || args[len(args)-2] != "-p" {
		t.Errorf("prompt must trail as `-p <prompt>`, got %v", args)
	}
}

// Research reads text that anyone can write, so the run that reads it gets a
// gate of its own, whatever the session that started it may do.
func TestGeminiResearchRunsUnderAReadOnlyGate(t *testing.T) {
	root := os.Getenv("AGM_AGY_GATE_ROOT")
	if _, err := agygate.EnsurePolicy(root, "agy-parent", "auto", []string{"Bash(*)", "Write(*)"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv(agygate.SessionEnv, "agy-parent")
	run := func(_ context.Context, _ string, _, env []string, _ string) ([]byte, error) {
		for tool, want := range map[string]string{
			"read_file": "allow", "search_web": "allow", "read_url_content": "allow",
			"write_file": "deny", "run_command": "deny", "invoke_subagent": "deny",
		} {
			var stdout bytes.Buffer
			payload := `{"toolCall":{"name":"` + tool + `","args":{"Path":"/tmp/x","CommandLine":"git status"}}}`
			agygate.RunHook(strings.NewReader(payload), &stdout, io.Discard, func(name string) string {
				value := ""
				for _, entry := range env {
					if rest, ok := strings.CutPrefix(entry, name+"="); ok {
						value = rest
					}
				}
				return value
			})
			if !strings.Contains(stdout.String(), `"decision":"`+want+`"`) {
				t.Errorf("%s in a research run: %s, want %s", tool, stdout.String(), want)
			}
		}
		return []byte("ok"), nil
	}
	expectNoPolicyLeftBehind(t)
	if _, err := runGeminiResearch(context.Background(), "q", geminiResearchOptions{agyPath: "/fake/agy"}, run); err != nil {
		t.Fatal(err)
	}
}

func expectNoPolicyLeftBehind(t *testing.T) {
	t.Helper()
	policies := func() []string {
		files, err := filepath.Glob(filepath.Join(os.Getenv("AGM_AGY_GATE_ROOT"), "*"))
		if err != nil {
			t.Fatal(err)
		}
		return files
	}
	before := policies()
	t.Cleanup(func() {
		if after := policies(); !slices.Equal(before, after) {
			t.Errorf("the run left its policy behind: %v, want %v", after, before)
		}
	})
}

func TestGeminiResearchDoesNotStartWithoutItsGate(t *testing.T) {
	hooksFile := filepath.Join(t.TempDir(), "hooks.json")
	if err := os.WriteFile(hooksFile, []byte(`{"hooks":`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGM_AGY_HOOKS_FILE", hooksFile)
	expectNoPolicyLeftBehind(t)
	run := func(context.Context, string, []string, []string, string) ([]byte, error) {
		t.Error("AGY was started without prompts and without the gate")
		return nil, nil
	}
	if _, err := runGeminiResearch(context.Background(), "q", geminiResearchOptions{agyPath: "/fake/agy"}, run); err == nil {
		t.Error("runGeminiResearch() reported no error")
	}
}

func TestBuildGeminiResearchArgsOmitsUnsetOptionals(t *testing.T) {
	args := buildGeminiResearchArgs("hi", geminiResearchOptions{})
	joined := strings.Join(args, " ")
	for _, unwanted := range []string{"--effort", "--model", "--print-timeout", "--add-dir"} {
		if strings.Contains(joined, unwanted) {
			t.Errorf("args %q should omit %q when unset", joined, unwanted)
		}
	}
}

func TestRunGeminiResearchSuccess(t *testing.T) {
	t.Setenv("GITHUB_PERSONAL_ACCESS_TOKEN", "ghp_fake")
	t.Setenv("GH_TOKEN", "gho_fake")
	var gotAgy string
	var gotArgs, gotEnv []string
	run := func(_ context.Context, agyPath string, args, env []string, _ string) ([]byte, error) {
		gotAgy = agyPath
		gotArgs = args
		gotEnv = env
		return []byte("  RAG augments an LLM with retrieved context. DONE-RAG\n"), nil
	}
	out, err := runGeminiResearch(context.Background(), "  what is RAG?  ", geminiResearchOptions{
		agyPath: "/fake/agy", timeout: time.Minute,
	}, run)
	if err != nil {
		t.Fatalf("runGeminiResearch: %v", err)
	}
	if out != "RAG augments an LLM with retrieved context. DONE-RAG" {
		t.Errorf("output not trimmed: %q", out)
	}
	if gotAgy != "/fake/agy" {
		t.Errorf("agy path = %q, want /fake/agy", gotAgy)
	}
	if gotArgs[len(gotArgs)-1] != "what is RAG?" {
		t.Errorf("prompt arg = %q, want trimmed 'what is RAG?'", gotArgs[len(gotArgs)-1])
	}
	// Sensitive vars must be scrubbed from the child environment.
	for _, e := range gotEnv {
		name, _, _ := strings.Cut(e, "=")
		if geminiResearchScrubbedEnvVars[name] {
			t.Errorf("child env leaked a sensitive var: %q", name)
		}
	}
}

func TestRunGeminiResearchEmptyPrompt(t *testing.T) {
	called := false
	run := func(context.Context, string, []string, []string, string) ([]byte, error) {
		called = true
		return nil, nil
	}
	if _, err := runGeminiResearch(context.Background(), "   ", geminiResearchOptions{agyPath: "/fake/agy"}, run); err == nil {
		t.Fatal("expected error for empty prompt")
	}
	if called {
		t.Fatal("must not invoke agy for an empty prompt")
	}
}

func TestRunGeminiResearchExecErrorSurfacesOutput(t *testing.T) {
	run := func(context.Context, string, []string, []string, string) ([]byte, error) {
		return []byte("account eligibility verification pending"), errors.New("exit status 1")
	}
	out, err := runGeminiResearch(context.Background(), "p", geminiResearchOptions{agyPath: "/fake/agy"}, run)
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "eligibility") {
		t.Errorf("error should include agy output, got %v", err)
	}
	if out != "account eligibility verification pending" {
		t.Errorf("partial output = %q", out)
	}
}

func TestResolveGeminiResearchPrompt(t *testing.T) {
	if got, _ := resolveGeminiResearchPrompt([]string{"what", "is", "RAG"}, "", strings.NewReader("")); got != "what is RAG" {
		t.Errorf("args prompt = %q", got)
	}
	if got, _ := resolveGeminiResearchPrompt(nil, "", strings.NewReader("piped prompt")); got != "piped prompt" {
		t.Errorf("stdin prompt = %q", got)
	}
}

func TestResolveGeminiResearchPromptRejectsOversizedStdin(t *testing.T) {
	// A stream larger than the cap is rejected (not silently truncated) so the
	// caller learns their prompt was cut.
	huge := strings.NewReader(strings.Repeat("x", maxGeminiResearchStdinBytes+4096))
	_, err := resolveGeminiResearchPrompt(nil, "", huge)
	if err == nil {
		t.Fatal("expected an error for oversized piped stdin")
	}
	if !strings.Contains(err.Error(), "exceeds") {
		t.Errorf("error should explain the size limit, got: %v", err)
	}
	// Input exactly at the cap is accepted.
	atCap := strings.NewReader(strings.Repeat("x", maxGeminiResearchStdinBytes))
	if _, err := resolveGeminiResearchPrompt(nil, "", atCap); err != nil {
		t.Errorf("input at the cap must be accepted, got: %v", err)
	}
}

func TestRunGeminiResearchRejectsNegativeTimeout(t *testing.T) {
	run := func(context.Context, string, []string, []string, string) ([]byte, error) {
		t.Fatal("must not launch agy with a negative timeout")
		return nil, nil
	}
	if _, err := runGeminiResearch(context.Background(), "p", geminiResearchOptions{agyPath: "/fake/agy", timeout: -time.Second}, run); err == nil {
		t.Fatal("expected an error for a negative timeout")
	}
}

func TestTruncateGeminiOutputRuneSafe(t *testing.T) {
	// Multi-byte runes must never be split mid-character.
	s := strings.Repeat("é", 10) // 2 bytes each
	got := truncateGeminiOutput(s, 4)
	if !utf8ValidString(got) {
		t.Errorf("truncated output is not valid UTF-8: %q", got)
	}
	if []rune(got)[0] != 'é' {
		t.Errorf("truncation split a rune: %q", got)
	}
}

func utf8ValidString(s string) bool {
	for _, r := range s {
		if r == '�' {
			return false
		}
	}
	return true
}
