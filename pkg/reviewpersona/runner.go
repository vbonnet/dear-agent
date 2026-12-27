package reviewpersona

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
)

// DefaultAPIModel is the model the API backend asks for when ModelEnv is
// unset. The CLI backends leave the choice to the signed-in Claude Code.
const DefaultAPIModel = anthropic.ModelClaudeOpus4_8

const apiMaxTokens = 4096

// CLIRunner runs the Claude Code CLI with the given arguments and environment
// and returns what it printed. Callers that bound external commands inject
// their own; ExecCLI is the plain default.
type CLIRunner func(ctx context.Context, args, env []string) (string, error)

// APICaller sends one system and user message to the Messages API.
type APICaller func(ctx context.Context, model, system, user string) (string, error)

// Runner asks a model to review an artifact as a persona.
type Runner struct {
	Backends []Backend
	RunCLI   CLIRunner
	CallAPI  APICaller
	// Environ is the environment the CLI starts from; nil means os.Environ().
	Environ []string
	// Model overrides the model for every backend when set.
	Model string
}

// Review runs one persona review. It tries each backend in order and moves
// to the next only when a backend turns down its credentials. Any other
// failure is returned at once: a review that broke is never replaced by a
// pass, and it is not quietly retried on a backend that costs more.
func (r Runner) Review(ctx context.Context, p Persona, phase, artifactName, content string) (Review, error) {
	if len(content) > MaxArtifactBytes {
		return Review{}, fmt.Errorf("artifact %s is %d bytes; review limit is %d", artifactName, len(content), MaxArtifactBytes)
	}
	if len(r.Backends) == 0 {
		return Review{}, ErrNoCredentials
	}
	system, user := systemPrompt(p, phase), userPrompt(artifactName, content)
	var refused []string
	for _, b := range r.Backends {
		text, err := r.generate(ctx, b, system, user)
		if errors.Is(err, ErrCredentials) {
			refused = append(refused, fmt.Sprintf("%s: %v", b, err))
			continue
		}
		if err != nil {
			return Review{}, fmt.Errorf("%s review via %s: %w", p.ID, b, err)
		}
		review, err := parseReview(text)
		if err != nil {
			return Review{}, fmt.Errorf("%s review via %s: %w", p.ID, b, err)
		}
		review.Persona, review.Backend = p.ID, b
		return review, nil
	}
	return Review{}, fmt.Errorf("%w (%s)", ErrNoCredentials, strings.Join(refused, "; "))
}

func (r Runner) generate(ctx context.Context, b Backend, system, user string) (string, error) {
	switch b {
	case BackendAPI:
		call := r.CallAPI
		if call == nil {
			call = CallMessagesAPI
		}
		model := r.Model
		if model == "" {
			model = string(DefaultAPIModel)
		}
		return call(ctx, model, system, user)
	case BackendOAuth, BackendVertex:
		run := r.RunCLI
		if run == nil {
			run = ExecCLI
		}
		environ := r.Environ
		if environ == nil {
			environ = os.Environ()
		}
		out, err := run(ctx, cliArgs(r.Model, system, user), cliEnv(environ, b))
		return cliResult(out, err)
	}
	return "", fmt.Errorf("unknown review backend %q", b)
}

// cliArgs runs one print-mode turn with every tool and MCP server off, so the
// reviewer can only read what it is given.
func cliArgs(model, system, user string) []string {
	args := []string{
		"-p", user,
		"--output-format", "json",
		"--system-prompt", system,
		"--tools", "",
		"--strict-mcp-config",
		"--no-session-persistence",
	}
	if model != "" {
		args = append(args, "--model", model)
	}
	return args
}

// cliEnv drops what would send the CLI down the wrong billing path or make it
// refuse to start inside another Claude Code session. On the OAuth backend an
// API key would take precedence over the subscription login, so it goes, and
// so do the Vertex and Bedrock switches.
func cliEnv(environ []string, b Backend) []string {
	drop := map[string]bool{
		"CLAUDECODE":             true,
		"CLAUDE_CODE_ENTRYPOINT": true,
		APIKeyEnv:                true,
		"ANTHROPIC_AUTH_TOKEN":   true,
	}
	if b == BackendOAuth {
		drop["CLAUDE_CODE_USE_VERTEX"] = true
		drop["CLAUDE_CODE_USE_BEDROCK"] = true
	}
	out := make([]string, 0, len(environ))
	for _, kv := range environ {
		name, _, _ := strings.Cut(kv, "=")
		if !drop[name] {
			out = append(out, kv)
		}
	}
	return out
}

type cliResultLine struct {
	Type    string `json:"type"`
	IsError bool   `json:"is_error"`
	Result  string `json:"result"`
}

// authFailureHints are phrases the Claude Code CLI prints when it has no
// usable login. Only these turn a failed run into ErrCredentials; every other
// failure stays a broken review.
var authFailureHints = []string{
	"invalid api key",
	"please run /login",
	"not logged in",
	"oauth token has expired",
	"oauth token revoked",
	"authentication_error",
	"authentication error",
	"not signed in",
	"isn't signed in",
}

func looksLikeAuthFailure(text string) bool {
	lower := strings.ToLower(text)
	for _, hint := range authFailureHints {
		if strings.Contains(lower, hint) {
			return true
		}
	}
	return false
}

// cliResult finds the CLI's JSON result line in its output, which may also
// hold stderr lines, and returns the answer text.
func cliResult(out string, runErr error) (string, error) {
	var res *cliResultLine
	sc := bufio.NewScanner(strings.NewReader(out))
	sc.Buffer(make([]byte, 0, 64<<10), 16<<20)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var candidate cliResultLine
		if json.Unmarshal(line, &candidate) == nil && candidate.Type == "result" {
			res = &candidate
		}
	}
	switch {
	case res != nil && res.IsError:
		if looksLikeAuthFailure(res.Result) {
			return "", fmt.Errorf("%w: %s", ErrCredentials, res.Result)
		}
		return "", fmt.Errorf("claude CLI reported an error: %s", res.Result)
	case res != nil && runErr == nil:
		return res.Result, nil
	case runErr != nil && looksLikeAuthFailure(out):
		return "", fmt.Errorf("%w: %w", ErrCredentials, runErr)
	case runErr != nil:
		return "", fmt.Errorf("claude CLI failed: %w (output: %s)", runErr, tail(out, 600))
	}
	return "", fmt.Errorf("claude CLI printed no result (output: %s)", tail(out, 600))
}

func tail(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return "..." + s[len(s)-n:]
}

// ExecCLI runs the Claude Code CLI with stdin detached, from the temporary
// directory so no repository instructions load into the review.
func ExecCLI(ctx context.Context, args, env []string) (string, error) {
	cmd := exec.CommandContext(ctx, claudeCLI, args...)
	cmd.Env = env
	cmd.Dir = os.TempDir()
	cmd.Stdin = nil
	// A child that keeps the output pipe open must not outlive the deadline.
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// CallMessagesAPI is the default API backend. It reads ANTHROPIC_API_KEY.
// A 401 or 403 is reported as ErrCredentials; anything else is a failure.
func CallMessagesAPI(ctx context.Context, model, system, user string) (string, error) {
	return callMessagesAPI(ctx, model, system, user)
}

func callMessagesAPI(ctx context.Context, model, system, user string, opts ...option.RequestOption) (string, error) {
	client := anthropic.NewClient(append([]option.RequestOption{option.WithMaxRetries(1)}, opts...)...)
	resp, err := client.Messages.New(ctx, anthropic.MessageNewParams{
		Model:     anthropic.Model(model),
		MaxTokens: apiMaxTokens,
		System:    []anthropic.TextBlockParam{{Text: system}},
		Messages:  []anthropic.MessageParam{anthropic.NewUserMessage(anthropic.NewTextBlock(user))},
	})
	if err != nil {
		var apiErr *anthropic.Error
		if errors.As(err, &apiErr) && (apiErr.StatusCode == http.StatusUnauthorized || apiErr.StatusCode == http.StatusForbidden) {
			return "", fmt.Errorf("%w: %w", ErrCredentials, err)
		}
		return "", err
	}
	if resp.StopReason != anthropic.StopReasonEndTurn {
		return "", fmt.Errorf("model stopped before end_turn: %s", resp.StopReason)
	}
	var b strings.Builder
	for _, block := range resp.Content {
		if t, ok := block.AsAny().(anthropic.TextBlock); ok {
			b.WriteString(t.Text)
		}
	}
	return b.String(), nil
}
