package reviewpersona

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

func fakeEnv(vars map[string]string, cli bool) Env {
	return Env{
		Getenv: func(k string) string { return vars[k] },
		LookPath: func(string) (string, error) {
			if cli {
				return "/usr/local/bin/claude", nil
			}
			return "", errors.New("not found")
		},
	}
}

func TestBuiltinRegistry(t *testing.T) {
	all, err := Parse(personasYAML)
	if err != nil {
		t.Fatalf("built-in registry: %v", err)
	}
	for _, id := range []string{"tech-lead", "security-engineer", "qa-engineer"} {
		if !all[id].CanBlock {
			t.Errorf("%s cannot block", id)
		}
	}
	if CanBlock("product-manager") {
		t.Error("product-manager can block")
	}
	if CanBlock("") || CanBlock("gemini") {
		t.Error("a review with no registered persona can block")
	}
}

func TestParseRejectsBadRegistries(t *testing.T) {
	cases := map[string]string{
		"second document": "version: 1\npersonas:\n  - {id: a, name: A, focus: f}\n---\nunknown: true\n",
		"misspelled key":  "version: 1\npersonas:\n  - {id: a, name: A, focus: f, canblock: true}\n",
		"duplicate id":    "version: 1\npersonas:\n  - {id: a, name: A, focus: f}\n  - {id: a, name: B, focus: g}\n",
		"bad id":          "version: 1\npersonas:\n  - {id: A_1, name: A, focus: f}\n",
		"no focus":        "version: 1\npersonas:\n  - {id: a, name: A}\n",
		"wrong version":   "version: 2\npersonas:\n  - {id: a, name: A, focus: f}\n",
		"empty":           "version: 1\npersonas: []\n",
	}
	for name, doc := range cases {
		if _, err := Parse([]byte(doc)); err == nil {
			t.Errorf("%s: parsed without error", name)
		}
	}
}

func TestResolvePicksOneBackendUnlessTheUserNamesThem(t *testing.T) {
	vertex := map[string]string{"CLAUDE_CODE_USE_VERTEX": "1", "ANTHROPIC_VERTEX_PROJECT_ID": "p", "CLOUD_ML_REGION": "us-east5"}
	cases := []struct {
		name     string
		vars     map[string]string
		cli      bool
		want     []Backend
		explicit bool
	}{
		{"nothing", nil, false, nil, false},
		{"subscription login only", nil, true, []Backend{BackendOAuth}, false},
		{"api key only", map[string]string{APIKeyEnv: "k"}, false, []Backend{BackendAPI}, false},
		{"both: the subscription alone, never a silent move to the key", map[string]string{APIKeyEnv: "k"}, true, []Backend{BackendOAuth}, false},
		{"vertex configured with the CLI: vertex alone", vertex, true, []Backend{BackendVertex}, false},
		{"vertex configured, an api key too: vertex alone", map[string]string{"CLAUDE_CODE_USE_VERTEX": "1", "ANTHROPIC_VERTEX_PROJECT_ID": "p", "CLOUD_ML_REGION": "us-east5", APIKeyEnv: "k"}, true, []Backend{BackendVertex}, false},
		{"vertex settings without the switch: the subscription", map[string]string{"ANTHROPIC_VERTEX_PROJECT_ID": "p", "CLOUD_ML_REGION": "us-east5"}, true, []Backend{BackendOAuth}, false},
		{"explicit api", map[string]string{BackendEnv: "api", APIKeyEnv: "k"}, true, []Backend{BackendAPI}, true},
		{"explicit order", map[string]string{BackendEnv: "api, oauth", APIKeyEnv: "k"}, true, []Backend{BackendAPI, BackendOAuth}, true},
		{"turned off", map[string]string{BackendEnv: "none", APIKeyEnv: "k"}, true, nil, true},
	}
	for _, tc := range cases {
		got, err := Resolve(fakeEnv(tc.vars, tc.cli))
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if !slices.Equal(got.Backends, tc.want) || got.Explicit != tc.explicit {
			t.Errorf("%s: got %+v, want %v explicit=%v", tc.name, got, tc.want, tc.explicit)
		}
	}
}

// TestResolveRejectsMisconfiguration: a backend the user named, or asked for
// with CLAUDE_CODE_USE_VERTEX=1, that cannot run is a configuration error and
// never a quiet switch to another backend (REVIEWPERSONA-05, 15).
func TestResolveRejectsMisconfiguration(t *testing.T) {
	vertexFull := map[string]string{"CLAUDE_CODE_USE_VERTEX": "1", "ANTHROPIC_VERTEX_PROJECT_ID": "p", "CLOUD_ML_REGION": "us-east5"}
	cases := map[string]struct {
		vars map[string]string
		cli  bool
	}{
		"unknown backend":                       {map[string]string{BackendEnv: "gpt"}, true},
		"api without a key":                     {map[string]string{BackendEnv: "api"}, true},
		"same backend twice":                    {map[string]string{BackendEnv: "oauth,oauth"}, true},
		"explicit oauth without the CLI":        {map[string]string{BackendEnv: "oauth", APIKeyEnv: "k"}, false},
		"explicit vertex without the CLI":       {merge(vertexFull, map[string]string{BackendEnv: "vertex"}), false},
		"explicit vertex without the switch":    {map[string]string{BackendEnv: "vertex", "ANTHROPIC_VERTEX_PROJECT_ID": "p", "CLOUD_ML_REGION": "us-east5"}, true},
		"explicit vertex without the project":   {map[string]string{BackendEnv: "vertex", "CLAUDE_CODE_USE_VERTEX": "1", "CLOUD_ML_REGION": "us-east5"}, true},
		"auto vertex switch, no project":        {map[string]string{"CLAUDE_CODE_USE_VERTEX": "1", "CLOUD_ML_REGION": "us-east5"}, true},
		"auto vertex switch, no region":         {map[string]string{"CLAUDE_CODE_USE_VERTEX": "1", "ANTHROPIC_VERTEX_PROJECT_ID": "p"}, true},
		"auto vertex switch, no CLI, a key set": {merge(vertexFull, map[string]string{APIKeyEnv: "k"}), false},
	}
	for name, tc := range cases {
		if sel, err := Resolve(fakeEnv(tc.vars, tc.cli)); err == nil {
			t.Errorf("%s resolved to %+v", name, sel)
		}
	}
}

const goodAnswer = `{"summary":"fine","findings":[]}`

const notSignedIn = `{"type":"result","is_error":true,"result":"Invalid API key · Please run /login"}`

func TestRunnerMovesToAnotherBackendOnlyInAnOrderTheUserNamed(t *testing.T) {
	p, err := Lookup("tech-lead")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	var tried []string
	refusingCLI := func(context.Context, []string, []string, string) (string, error) {
		tried = append(tried, "oauth")
		return notSignedIn, errors.New("exit status 1")
	}
	payingAPI := func(context.Context, string, string, string) (string, error) {
		tried = append(tried, "api")
		return goodAnswer, nil
	}
	both := []Backend{BackendOAuth, BackendAPI}

	// Automatic: the refused subscription is a missing login, and the API
	// key is never tried behind the user's back.
	r := Runner{Backends: both, Environ: []string{}, RunCLI: refusingCLI, CallAPI: payingAPI}
	if _, err := r.Review(ctx, p, "PLAN", "PLAN-design.md", "doc"); !errors.Is(err, ErrNoCredentials) {
		t.Errorf("automatic refusal gave %v, want ErrNoCredentials", err)
	}
	if !slices.Equal(tried, []string{"oauth"}) {
		t.Errorf("automatic resolution tried %v, want only oauth", tried)
	}

	// Explicit order: the user chose to fall back to the key.
	tried = nil
	r.Explicit = true
	review, err := r.Review(ctx, p, "PLAN", "PLAN-design.md", "doc")
	if err != nil || review.Backend != BackendAPI || !slices.Equal(tried, []string{"oauth", "api"}) {
		t.Errorf("explicit order gave %+v, %v after %v", review, err, tried)
	}

	// Explicit backends that all refuse are a configured reviewer failing.
	r.CallAPI = func(context.Context, string, string, string) (string, error) { return "", ErrCredentials }
	if _, err := r.Review(ctx, p, "PLAN", "PLAN-design.md", "doc"); !errors.Is(err, ErrConfiguredBackendRefused) || errors.Is(err, ErrNoCredentials) {
		t.Errorf("explicit refusal gave %v, want ErrConfiguredBackendRefused", err)
	}

	// A broken run never falls through, explicit or not.
	tried = nil
	r.CallAPI = payingAPI
	r.RunCLI = func(context.Context, []string, []string, string) (string, error) {
		tried = append(tried, "oauth")
		return "panic: runtime error", errors.New("exit status 2")
	}
	if _, err := r.Review(ctx, p, "PLAN", "PLAN-design.md", "doc"); err == nil || errors.Is(err, ErrNoCredentials) || errors.Is(err, ErrConfiguredBackendRefused) {
		t.Errorf("a broken CLI run gave %v, want a review failure", err)
	}
	if !slices.Equal(tried, []string{"oauth"}) {
		t.Errorf("a broken review fell through to %v", tried)
	}

	// A cancelled caller stops the review before it starts.
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := r.Review(cancelled, p, "PLAN", "PLAN-design.md", "doc"); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled review gave %v", err)
	}
}

func TestCLIGetsThePromptOnStandardInput(t *testing.T) {
	p, _ := Lookup("qa-engineer")
	// Larger than Linux's 128 KiB limit on a single argument.
	artifact := strings.Repeat("x", 200<<10)
	var gotArgs []string
	var gotStdin string
	r := Runner{Backends: []Backend{BackendOAuth}, Environ: []string{}, RunCLI: func(_ context.Context, args, _ []string, stdin string) (string, error) {
		gotArgs, gotStdin = args, stdin
		line, _ := json.Marshal(map[string]any{"type": "result", "is_error": false, "result": goodAnswer})
		return string(line), nil
	}}
	if _, err := r.Review(context.Background(), p, "PLAN", "PLAN-design.md", artifact); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(gotStdin, artifact) {
		t.Errorf("stdin holds %d bytes, not the artifact", len(gotStdin))
	}
	for _, a := range gotArgs {
		if len(a) > 64<<10 {
			t.Errorf("an argument is %d bytes; the artifact must not travel in argv", len(a))
		}
	}
}

func TestCLIEnvKeepsEachBackendOnItsOwnPath(t *testing.T) {
	env := []string{"PATH=/bin", APIKeyEnv + "=k", "CLAUDECODE=1", "CLAUDE_CODE_USE_VERTEX=1",
		OAuthTokenEnv + "=t", "ANTHROPIC_BASE_URL=https://proxy.example", "ANTHROPIC_AUTH_TOKEN=b"}
	if got, want := cliEnv(env, BackendOAuth), []string{"PATH=/bin", OAuthTokenEnv + "=t"}; !slices.Equal(got, want) {
		t.Errorf("oauth env = %v, want %v", got, want)
	}
	if got, want := cliEnv(env, BackendVertex), []string{"PATH=/bin", "CLAUDE_CODE_USE_VERTEX=1"}; !slices.Equal(got, want) {
		t.Errorf("vertex env = %v, want %v", got, want)
	}
}

func TestCLIArgsTurnToolsOff(t *testing.T) {
	flagValue := func(args []string, flag string) (string, bool) {
		for i, a := range args {
			if a == flag && i+1 < len(args) {
				return args[i+1], true
			}
		}
		return "", false
	}
	args := cliArgs("", "sys")
	if v, ok := flagValue(args, "--tools"); !ok || v != "" {
		t.Errorf("--tools is followed by %q, want an empty argument: %q", v, args)
	}
	if v, ok := flagValue(args, "--output-format"); !ok || v != "json" {
		t.Errorf("--output-format is %q: %q", v, args)
	}
	if v, ok := flagValue(args, "--system-prompt"); !ok || v != "sys" {
		t.Errorf("--system-prompt is %q: %q", v, args)
	}
	for _, flag := range []string{"-p", "--strict-mcp-config", "--no-session-persistence"} {
		if !slices.Contains(args, flag) {
			t.Errorf("args %q lack %s", args, flag)
		}
	}
	if slices.Contains(args, "--model") {
		t.Error("an unset model was passed")
	}

	withModel := cliArgs("claude-opus-4-8", "sys")
	if v, ok := flagValue(withModel, "--model"); !ok || v != "claude-opus-4-8" {
		t.Errorf("--model is %q: %q", v, withModel)
	}
	if v, _ := flagValue(withModel, "--tools"); v != "" {
		t.Errorf("--tools lost its empty argument with a model set: %q", withModel)
	}
}

// TestReviewCancelledMidRunIsNotAnAnswer: a CLI run that returns a good
// answer as the caller cancels is a failure, never an approval.
func TestReviewCancelledMidRunIsNotAnAnswer(t *testing.T) {
	p, _ := Lookup("tech-lead")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := Runner{Backends: []Backend{BackendOAuth}, Environ: []string{}, RunCLI: func(context.Context, []string, []string, string) (string, error) {
		cancel()
		line, _ := json.Marshal(map[string]any{"type": "result", "is_error": false, "result": goodAnswer})
		return string(line), nil
	}}
	if review, err := r.Review(ctx, p, "PLAN", "PLAN-design.md", "doc"); !errors.Is(err, context.Canceled) {
		t.Errorf("a review cancelled mid-run gave %+v, %v", review, err)
	}
}

// TestReviewKilledByCancelIsNotAMissingLogin: a child killed by the
// caller's cancel reports an exit error, not the context's. Even when it had
// already printed "not signed in", the review is a cancelled failure, never
// ErrNoCredentials (REVIEWPERSONA-16).
func TestReviewKilledByCancelIsNotAMissingLogin(t *testing.T) {
	p, _ := Lookup("tech-lead")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := Runner{Backends: []Backend{BackendOAuth}, Environ: []string{}, RunCLI: func(context.Context, []string, []string, string) (string, error) {
		cancel()
		return notSignedIn, &exec.ExitError{}
	}}
	_, err := r.Review(ctx, p, "PLAN", "PLAN-design.md", "doc")
	if errors.Is(err, ErrNoCredentials) || errors.Is(err, ErrCredentials) || !errors.Is(err, context.Canceled) {
		t.Errorf("a review killed by cancel gave %v, want context.Canceled and no credentials error", err)
	}
}

// TestCLIResultReadsALoginMessageOnlyWithoutAResult: a run that printed a
// structured, non-error result and then exited non-zero is an execution
// failure, even when the review text mentions a login (REVIEWPERSONA-09).
func TestCLIResultReadsALoginMessageOnlyWithoutAResult(t *testing.T) {
	exit := errors.New("exit status 1")
	for _, review := range []string{"Handle the empty selection", "Handle the not logged in message"} {
		line, _ := json.Marshal(map[string]any{"type": "result", "is_error": false, "result": review})
		_, err := cliResult(string(line), exit)
		if err == nil || errors.Is(err, ErrCredentials) || !errors.Is(err, exit) {
			t.Errorf("review %q: got %v, want the exit failure", review, err)
		}
	}
	// With no result line, a login message in the output is still refused credentials.
	if _, err := cliResult("Error: not logged in · Please run /login", exit); !errors.Is(err, ErrCredentials) {
		t.Errorf("bare login message gave %v", err)
	}
}

// TestCLIResultPutsExecutionFailuresFirst: a run that was cancelled, timed
// out or truncated is a failure even when its output reads "not signed in",
// so it never becomes a missing login (a skip) or a move to the next backend.
func TestCLIResultPutsExecutionFailuresFirst(t *testing.T) {
	for name, runErr := range map[string]error{
		"cancelled": fmt.Errorf("stopped: %w", context.Canceled),
		"timed out": fmt.Errorf("timed out: %w", context.DeadlineExceeded),
		"truncated": fmt.Errorf("output: %w", ErrCLIOutputTruncated),
	} {
		_, err := cliResult(notSignedIn, runErr)
		if err == nil || errors.Is(err, ErrCredentials) {
			t.Errorf("%s: got %v, want an execution failure", name, err)
		}
		if !errors.Is(err, runErr) {
			t.Errorf("%s: %v does not wrap the run error", name, err)
		}
	}
	// An ordinary refused login is still a credentials refusal.
	if _, err := cliResult(notSignedIn, errors.New("exit status 1")); !errors.Is(err, ErrCredentials) {
		t.Errorf("refused login gave %v", err)
	}
}

func TestCLIResult(t *testing.T) {
	out := "warning: something on stderr\n" + `{"type":"result","is_error":false,"result":"answer"}` + "\n"
	if got, err := cliResult(out, nil); err != nil || got != "answer" {
		t.Errorf("got %q, %v", got, err)
	}
	if _, err := cliResult(`{"type":"result","is_error":true,"result":"OAuth token has expired"}`, errors.New("exit 1")); !errors.Is(err, ErrCredentials) {
		t.Errorf("expired token gave %v", err)
	}
	// Shape and wording as the Claude Code CLI printed them on Dec 26, 2026,
	// when it had no login.
	unsigned := `{"type":"result","subtype":"success","is_error":true,"result":"Authentication error · Claude Code isn't signed in","terminal_reason":"api_error"}`
	if _, err := cliResult(unsigned, errors.New("exit status 1")); !errors.Is(err, ErrCredentials) {
		t.Errorf("unsigned CLI gave %v", err)
	}
	if _, err := cliResult(`{"type":"result","is_error":true,"result":"overloaded"}`, errors.New("exit 1")); err == nil || errors.Is(err, ErrCredentials) {
		t.Errorf("overload gave %v, want a plain failure", err)
	}
	if _, err := cliResult("", nil); err == nil {
		t.Error("empty output accepted")
	}
}

func TestParseReview(t *testing.T) {
	r, err := parseReview("Here you go:\n```json\n" + `{"summary":"s","findings":[{"severity":"high","message":"m"}]}` + "\n```")
	if err != nil || len(r.Findings) != 1 {
		t.Fatalf("fenced answer: %+v, %v", r, err)
	}
	for _, bad := range []string{"no json", `{"summary":"","findings":[]}`, `{"summary":"s","findings":[{"severity":"urgent","message":"m"}]}`} {
		if _, err := parseReview(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

// TestRepeatedFieldsCannotHideAFinding pins that an answer which gives a field
// twice is no answer. The later value would replace the earlier one, so an
// empty list could clear a HIGH finding.
func TestRepeatedFieldsCannotHideAFinding(t *testing.T) {
	const finding = `{"severity":"HIGH","message":"broken"}`
	for name, answer := range map[string]string{
		"cleared list":     `{"summary":"stop","findings":[` + finding + `],"findings":[]}`,
		"other case":       `{"summary":"stop","findings":[` + finding + `],"Findings":[]}`,
		"lowered severity": `{"summary":"stop","findings":[{"severity":"HIGH","severity":"LOW","message":"broken"}]}`,
	} {
		if r, err := parseReview(answer); err == nil {
			t.Errorf("%s: accepted %+v", name, r)
		}
	}
	if r, err := parseReview(`{"Summary":"stop","FINDINGS":[` + finding + `]}`); err != nil || len(r.Findings) != 1 {
		t.Errorf("an answer in another case is still read: %+v, %v", r, err)
	}
}

// TestCancelledReviewIsNotAMissingLogin pins that a caller who gave up hears
// so even where no review could have run, because a missing login may be
// skipped.
func TestCancelledReviewIsNotAMissingLogin(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := (Runner{}).Review(ctx, Persona{ID: "qa-engineer"}, "PLAN", "plan.md", "plan")
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrNoCredentials) {
		t.Errorf("err = %v, want the cancellation", err)
	}
}

func TestReviewRejectsOversizeArtifacts(t *testing.T) {
	r := Runner{Backends: []Backend{BackendAPI}, CallAPI: func(context.Context, string, string, string) (string, error) { return goodAnswer, nil }}
	p, _ := Lookup("qa-engineer")
	if _, err := r.Review(context.Background(), p, "PLAN", "big.md", strings.Repeat("x", MaxArtifactBytes+1)); err == nil {
		t.Error("oversize artifact reviewed")
	}
}

func merge(a, b map[string]string) map[string]string {
	out := maps.Clone(a)
	maps.Copy(out, b)
	return out
}
