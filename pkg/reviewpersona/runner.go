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

// messagesAPIBaseURL is the public Anthropic API, the API backend's only
// endpoint. It is a variable only so tests can point it at a local server;
// nothing outside the package can change it.
var messagesAPIBaseURL = "https://api.anthropic.com/"

// CLIRunner runs the Claude Code CLI with the given arguments, environment
// and standard input, and returns what it printed. The prompt travels on
// standard input because Linux caps one argument at 128 KiB, below
// MaxArtifactBytes. Callers that bound external commands inject their own;
// ExecCLI is the plain default.
type CLIRunner func(ctx context.Context, args, env []string, stdin string) (string, error)

// APICaller sends one system and user message to the Messages API.
type APICaller func(ctx context.Context, model, system, user string) (string, error)

// Runner asks a model to review an artifact as a persona.
type Runner struct {
	Backends []Backend
	// Explicit marks backends the user named (Selection.Explicit). Only
	// then may a refusal move on to the next backend, and only then is a
	// refusal by every backend a configured failure.
	Explicit bool
	RunCLI   CLIRunner
	CallAPI  APICaller
	// Environ is the environment the CLI starts from; nil means os.Environ().
	Environ []string
	// Model overrides the model for every backend when set.
	Model string
}

// Review runs one persona review. It moves to the next backend only when a
// backend turns down its credentials and the user named the order. Any other
// failure is returned at once: a review that broke is never replaced by a
// pass, and it is not retried on a backend that bills differently.
func (r Runner) Review(ctx context.Context, p Persona, phase, artifactName, content string) (Review, error) {
	// Before anything else: a missing login may be skipped, a cancelled
	// review may not.
	if err := ctx.Err(); err != nil {
		return Review{}, fmt.Errorf("%s review: %w", p.ID, err)
	}
	if len(content) > MaxArtifactBytes {
		return Review{}, fmt.Errorf("artifact %s is %d bytes; review limit is %d", artifactName, len(content), MaxArtifactBytes)
	}
	if len(r.Backends) == 0 {
		return Review{}, ErrNoCredentials
	}
	backends := r.Backends
	if !r.Explicit {
		backends = backends[:1]
	}
	system, user := systemPrompt(p, phase), userPrompt(artifactName, content)
	var refused []string
	for _, b := range backends {
		if err := ctx.Err(); err != nil {
			return Review{}, fmt.Errorf("%s review: %w", p.ID, err)
		}
		text, err := r.generate(ctx, b, system, user)
		if ctxErr := ctx.Err(); ctxErr != nil {
			// The caller gave up while the backend was answering. Whatever
			// came back, an answer or a refusal, is not read: a cut-short
			// review never passes and never becomes a missing login
			// (REVIEWPERSONA-16).
			switch {
			case err == nil || errors.Is(err, ctxErr):
				return Review{}, fmt.Errorf("%s review via %s: %w", p.ID, b, ctxErr)
			case errors.Is(err, ErrCredentials):
				// Keep the refusal's text but not its sentinel, so the
				// caller can't take a cancelled review for refused
				// credentials.
				return Review{}, fmt.Errorf("%s review via %s: %w (backend also said: %s)", p.ID, b, ctxErr, err.Error())
			default:
				return Review{}, fmt.Errorf("%s review via %s: %w: %w", p.ID, b, ctxErr, err)
			}
		}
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
	if r.Explicit {
		return Review{}, fmt.Errorf("%w (%s)", ErrConfiguredBackendRefused, strings.Join(refused, "; "))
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
		out, err := run(ctx, cliArgs(r.Model, system), cliEnv(environ, b), user)
		if ctxErr := ctx.Err(); ctxErr != nil {
			// The caller gave up while the run was going or as it ended.
			// A killed child reports an exit error rather than the
			// context's, so the caller's error is kept on top of it: a
			// cut-short review never counts, and its output, a "not signed
			// in" line included, is not read (REVIEWPERSONA-16).
			if err == nil {
				err = ctxErr
			} else if !errors.Is(err, ctxErr) {
				err = fmt.Errorf("%w: %w", ctxErr, err)
			}
		}
		return cliResult(out, err)
	}
	return "", fmt.Errorf("unknown review backend %q", b)
}

// cliArgs runs one print-mode turn with every tool and MCP server off, so the
// reviewer can only read what it is given. The prompt comes on standard input.
func cliArgs(model, system string) []string {
	args := []string{
		"-p",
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

// cliEnv keeps each CLI backend on its own billing path and endpoint. Both
// drop the API key, a bearer token and a base URL override, any of which
// would send the call somewhere other than the backend chosen, and the
// nested-session markers that make the CLI refuse to start inside another
// Claude Code session. OAuth also drops the cloud-provider switches; Vertex
// drops the subscription token.
func cliEnv(environ []string, b Backend) []string {
	drop := map[string]bool{
		"CLAUDECODE":             true,
		"CLAUDE_CODE_ENTRYPOINT": true,
		APIKeyEnv:                true,
		"ANTHROPIC_AUTH_TOKEN":   true,
		"ANTHROPIC_BASE_URL":     true,
	}
	switch b {
	case BackendOAuth:
		drop["CLAUDE_CODE_USE_VERTEX"] = true
		drop["CLAUDE_CODE_USE_BEDROCK"] = true
		drop["CLAUDE_CODE_USE_FOUNDRY"] = true
	case BackendVertex:
		drop[OAuthTokenEnv] = true
		drop["CLAUDE_CODE_USE_BEDROCK"] = true
		drop["CLAUDE_CODE_USE_FOUNDRY"] = true
	case BackendAPI:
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

// ErrCLIOutputTruncated marks a CLI run whose output was cut to fit a limit,
// so what it printed cannot be read as the whole answer.
var ErrCLIOutputTruncated = errors.New("claude CLI output was truncated")

// cliResult reads the CLI's answer. A run that was cancelled, timed out or
// had its output cut is a failure first, whatever the output says: reading a
// "not signed in" line from it would turn a review that was cut short into a
// missing login, a skip, or a move to the next backend.
func cliResult(out string, runErr error) (string, error) {
	if cutShort(runErr) {
		return "", fmt.Errorf("claude CLI did not finish: %w", runErr)
	}
	res := lastResultLine(out)
	switch {
	case res != nil && res.IsError:
		if looksLikeAuthFailure(res.Result) {
			return "", fmt.Errorf("%w: %s", ErrCredentials, res.Result)
		}
		return "", fmt.Errorf("claude CLI reported an error: %s", res.Result)
	case res != nil && runErr == nil:
		return res.Result, nil
	case res == nil && runErr != nil && looksLikeAuthFailure(out):
		// Only output with no structured result is read for a login
		// message: once a result line parsed, the text around it is the
		// review itself, and a failed run with one is an execution failure.
		return "", fmt.Errorf("%w: %w", ErrCredentials, runErr)
	case runErr != nil:
		return "", fmt.Errorf("claude CLI failed: %w (output: %s)", runErr, tail(out, 600))
	}
	return "", fmt.Errorf("claude CLI printed no result (output: %s)", tail(out, 600))
}

func cutShort(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrCLIOutputTruncated)
}

// lastResultLine finds the CLI's last JSON result line in its output, which
// may also hold stderr lines.
func lastResultLine(out string) *cliResultLine {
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
	return res
}

func tail(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return "..." + s[len(s)-n:]
}

// ExecCLI runs the Claude Code CLI with the prompt on standard input, from
// the temporary directory so no repository instructions load into the review.
func ExecCLI(ctx context.Context, args, env []string, stdin string) (string, error) {
	cmd := exec.CommandContext(ctx, claudeCLI, args...)
	cmd.Env = env
	cmd.Dir = os.TempDir()
	cmd.Stdin = strings.NewReader(stdin)
	// A child that keeps the output pipe open must not outlive the deadline.
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// CallMessagesAPI is the default API backend. It reads ANTHROPIC_API_KEY.
// A 401 or 403 is reported as ErrCredentials; anything else is a failure.
func CallMessagesAPI(ctx context.Context, model, system, user string) (string, error) {
	// A direct caller may skip Resolve, so apply its rule here too: a blank
	// key is a missing login, found before any request goes out.
	if err := ctx.Err(); err != nil {
		return "", err
	}
	key := os.Getenv(APIKeyEnv)
	if strings.TrimSpace(key) == "" {
		return "", fmt.Errorf("%w: %s is not set", ErrCredentials, APIKeyEnv)
	}
	// Name the key and endpoint explicitly, so a base URL left in the
	// environment for another tool cannot redirect the call. An explicit key
	// also keeps the SDK from reaching for a bearer token or a profile.
	return callMessagesAPI(ctx, model, system, user,
		option.WithAPIKey(key),
		option.WithBaseURL(messagesAPIBaseURL))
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
