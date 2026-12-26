package reviewpersona

import (
	"context"
	"errors"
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
		"misspelled key": "version: 1\npersonas:\n  - {id: a, name: A, focus: f, canblock: true}\n",
		"duplicate id":   "version: 1\npersonas:\n  - {id: a, name: A, focus: f}\n  - {id: a, name: B, focus: g}\n",
		"bad id":         "version: 1\npersonas:\n  - {id: A_1, name: A, focus: f}\n",
		"no focus":       "version: 1\npersonas:\n  - {id: a, name: A}\n",
		"wrong version":  "version: 2\npersonas:\n  - {id: a, name: A, focus: f}\n",
		"empty":          "version: 1\npersonas: []\n",
	}
	for name, doc := range cases {
		if _, err := Parse([]byte(doc)); err == nil {
			t.Errorf("%s: parsed without error", name)
		}
	}
}

func TestResolvePrefersOAuthAndKeepsTheAPIPath(t *testing.T) {
	cases := []struct {
		name string
		vars map[string]string
		cli  bool
		want []Backend
	}{
		{"nothing", nil, false, nil},
		{"subscription login only", nil, true, []Backend{BackendOAuth}},
		{"api key only", map[string]string{APIKeyEnv: "k"}, false, []Backend{BackendAPI}},
		{"both: oauth first", map[string]string{APIKeyEnv: "k"}, true, []Backend{BackendOAuth, BackendAPI}},
		{"vertex", map[string]string{"CLAUDE_CODE_USE_VERTEX": "1", "ANTHROPIC_VERTEX_PROJECT_ID": "p", "CLOUD_ML_REGION": "us-east5"}, true, []Backend{BackendOAuth, BackendVertex}},
		{"explicit api", map[string]string{BackendEnv: "api", APIKeyEnv: "k"}, true, []Backend{BackendAPI}},
		{"explicit order", map[string]string{BackendEnv: "api, oauth", APIKeyEnv: "k"}, true, []Backend{BackendAPI, BackendOAuth}},
		{"turned off", map[string]string{BackendEnv: "none", APIKeyEnv: "k"}, true, nil},
	}
	for _, tc := range cases {
		got, err := Resolve(fakeEnv(tc.vars, tc.cli))
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestResolveRejectsMisconfiguration(t *testing.T) {
	if _, err := Resolve(fakeEnv(map[string]string{BackendEnv: "gpt"}, true)); err == nil {
		t.Error("unknown backend accepted")
	}
	if _, err := Resolve(fakeEnv(map[string]string{BackendEnv: "api"}, true)); err == nil {
		t.Error("api named without a key accepted")
	}
}

const goodAnswer = `{"summary":"fine","findings":[]}`

func TestRunnerFallsThroughOnlyOnRefusedCredentials(t *testing.T) {
	p, err := Lookup("tech-lead")
	if err != nil {
		t.Fatal(err)
	}
	var tried []string
	r := Runner{
		Backends: []Backend{BackendOAuth, BackendAPI},
		Environ:  []string{},
		RunCLI: func(context.Context, []string, []string) (string, error) {
			tried = append(tried, "oauth")
			return `{"type":"result","is_error":true,"result":"Invalid API key · Please run /login"}`, errors.New("exit status 1")
		},
		CallAPI: func(context.Context, string, string, string) (string, error) {
			tried = append(tried, "api")
			return goodAnswer, nil
		},
	}
	review, err := r.Review(context.Background(), p, "PLAN", "PLAN-design.md", "doc")
	if err != nil {
		t.Fatal(err)
	}
	if review.Backend != BackendAPI || !slices.Equal(tried, []string{"oauth", "api"}) {
		t.Errorf("backend %s after %v, want api after oauth", review.Backend, tried)
	}

	tried = nil
	r.RunCLI = func(context.Context, []string, []string) (string, error) {
		tried = append(tried, "oauth")
		return "panic: runtime error", errors.New("exit status 2")
	}
	if _, err := r.Review(context.Background(), p, "PLAN", "PLAN-design.md", "doc"); err == nil || errors.Is(err, ErrNoCredentials) {
		t.Errorf("a broken CLI run gave %v, want a review failure", err)
	}
	if !slices.Equal(tried, []string{"oauth"}) {
		t.Errorf("a broken review fell through to %v", tried)
	}

	r.CallAPI = func(context.Context, string, string, string) (string, error) {
		return "", ErrCredentials
	}
	r.RunCLI = func(context.Context, []string, []string) (string, error) {
		return "Not logged in", errors.New("exit status 1")
	}
	if _, err := r.Review(context.Background(), p, "PLAN", "PLAN-design.md", "doc"); !errors.Is(err, ErrNoCredentials) {
		t.Errorf("every backend refusing gave %v, want ErrNoCredentials", err)
	}
}

func TestCLIEnvKeepsOAuthOnTheSubscription(t *testing.T) {
	env := []string{"PATH=/bin", APIKeyEnv + "=k", "CLAUDECODE=1", "CLAUDE_CODE_USE_VERTEX=1", OAuthTokenEnv + "=t"}
	got := cliEnv(env, BackendOAuth)
	want := []string{"PATH=/bin", OAuthTokenEnv + "=t"}
	if !slices.Equal(got, want) {
		t.Errorf("oauth env = %v, want %v", got, want)
	}
	if v := cliEnv(env, BackendVertex); !slices.Contains(v, "CLAUDE_CODE_USE_VERTEX=1") || slices.Contains(v, APIKeyEnv+"=k") {
		t.Errorf("vertex env = %v", v)
	}
}

func TestCLIArgsTurnToolsOff(t *testing.T) {
	args := strings.Join(cliArgs("", "sys", "user"), " ")
	for _, want := range []string{"--output-format json", "--tools ", "--strict-mcp-config", "--no-session-persistence"} {
		if !strings.Contains(args, want) {
			t.Errorf("args %q lack %q", args, want)
		}
	}
	if strings.Contains(args, "--model") {
		t.Error("an unset model was passed")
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

func TestReviewRejectsOversizeArtifacts(t *testing.T) {
	r := Runner{Backends: []Backend{BackendAPI}, CallAPI: func(context.Context, string, string, string) (string, error) { return goodAnswer, nil }}
	p, _ := Lookup("qa-engineer")
	if _, err := r.Review(context.Background(), p, "PLAN", "big.md", strings.Repeat("x", MaxArtifactBytes+1)); err == nil {
		t.Error("oversize artifact reviewed")
	}
}
