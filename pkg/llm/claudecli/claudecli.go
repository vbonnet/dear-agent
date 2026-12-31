// Package claudecli runs one-shot, schema-constrained prompts through the
// unmodified Claude Code CLI (`claude -p`).
//
// It exists so callers can use whatever login Claude Code already has (a
// Claude subscription, or CLAUDE_CODE_OAUTH_TOKEN from `claude setup-token`)
// instead of an API key. It never calls the Messages API itself and never
// reads or forwards OAuth credentials: authentication stays inside the CLI.
//
// Each call runs in a fresh, empty temporary working directory, without the
// user's customizations (CLAUDE.md, memory, hooks, skills), tools, MCP
// servers, slash commands, user settings or session persistence. The child
// environment is an allowlist: API keys, provider and endpoint overrides and
// parent-session variables never reach the CLI. The CLI ignores user
// settings, including credential and endpoint overrides. Administrator
// policies still apply. The flag set
// is built by Client.args, the options Available probes are requiredFlags,
// and the environment allowlist is allowedEnv.
package claudecli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

// Defaults applied by New when a Config field is zero.
const (
	DefaultBinary = "claude"
	// DefaultMaxTurns leaves room for schema retries: a clean structured
	// answer already takes two turns, and with no tools enabled the only
	// extra turns are retried StructuredOutput calls.
	DefaultMaxTurns      = 5
	DefaultTimeout       = 5 * time.Minute
	DefaultGracePeriod   = 10 * time.Second
	DefaultMaxConcurrent = 2
	DefaultMaxRetries    = 2
	DefaultRetryBackoff  = 10 * time.Second
)

const (
	// probeTimeout bounds the `claude --help` check in Available.
	probeTimeout = 15 * time.Second
	// maxOutputBytes bounds how much CLI output is read back.
	maxOutputBytes = 16 << 20
)

// Sentinel errors. Use errors.Is to classify a Run error.
var (
	// ErrTimeout means the call exceeded Config.Timeout and was interrupted.
	ErrTimeout = errors.New("claude CLI timed out")
	// ErrRateLimited means the CLI reported a short-lived rate-limit or
	// overload error. Run retries these up to Config.MaxRetries.
	ErrRateLimited = errors.New("claude CLI rate limited")
	// ErrUsageLimit means the account hit a usage cap that resets later.
	// Run does not retry it.
	ErrUsageLimit = errors.New("claude CLI usage limit reached")
	// ErrMaxTurns means the CLI stopped at Config.MaxTurns without an answer.
	ErrMaxTurns = errors.New("claude CLI hit the turn limit")
	// ErrNoStructuredOutput means the CLI succeeded but returned no
	// structured_output for the requested schema.
	ErrNoStructuredOutput = errors.New("claude CLI returned no structured_output")
	// ErrUnsupportedCLI means the installed CLI lacks an option Run needs.
	ErrUnsupportedCLI = errors.New("claude CLI lacks a required option")
)

// requiredFlags are the isolation options Run passes that `claude --help`
// lists. --max-turns and --system-prompt-file are passed too but are hidden
// from --help, so they are not probed.
var requiredFlags = []string{
	"--json-schema",
	"--safe-mode",
	"--setting-sources",
	"--strict-mcp-config",
	"--disable-slash-commands",
	"--no-session-persistence",
	"--tools",
}

// Config controls how the CLI is invoked. Zero values take the defaults above.
type Config struct {
	// Binary is the CLI executable name or path. Default "claude" from PATH.
	Binary string
	// Model is passed to --model (an alias such as "sonnet" or a full name).
	// Empty lets the CLI choose.
	Model string
	// Effort is passed to --effort when non-empty (low, medium, high, ...).
	Effort string
	// MaxTurns is passed to --max-turns.
	MaxTurns int
	// Timeout bounds one CLI invocation (wall clock).
	Timeout time.Duration
	// GracePeriod is how long to wait after SIGINT before killing the CLI.
	GracePeriod time.Duration
	// MaxConcurrent caps simultaneous CLI processes per Client.
	MaxConcurrent int
	// MaxRetries is the number of extra attempts after a rate-limit error.
	// Set to a negative value to disable retries.
	MaxRetries int
	// RetryBackoff is the wait before the first retry; it doubles each time.
	RetryBackoff time.Duration
}

// Request is one prompt with a required JSON Schema for the answer.
type Request struct {
	// Prompt is the user message. It is sent on stdin, not argv.
	Prompt string
	// SystemPrompt replaces Claude Code's default system prompt.
	SystemPrompt string
	// Schema is the JSON Schema passed to --json-schema.
	Schema json.RawMessage
}

// Result is a successful, schema-validated answer.
type Result struct {
	// Structured is the raw structured_output object.
	Structured json.RawMessage
	// CostUSD is the CLI's reported list-price cost estimate. On a
	// subscription login this is informational, not a charge.
	CostUSD float64
	// CostReported distinguishes a zero estimate from absent or invalid data.
	CostReported bool
	// NumTurns is the number of model turns the CLI reports.
	NumTurns int
	// Attempts is the number of CLI invocations, including retries.
	Attempts int
}

// ResultError is an error reported by the CLI itself, either in its JSON
// result or by a non-zero exit without a parsable result.
type ResultError struct {
	Subtype   string // CLI result subtype, when present
	Message   string // CLI result text or stderr tail
	APIStatus int    // api_error_status, 0 when absent
	ExitCode  int    // process exit code, 0 when the process exited cleanly
	kind      error  // ErrRateLimited, ErrUsageLimit, ErrMaxTurns or nil
}

func (e *ResultError) Error() string {
	var b strings.Builder
	if e.kind != nil {
		b.WriteString(e.kind.Error())
	} else {
		b.WriteString("claude CLI error")
	}
	if e.ExitCode != 0 {
		fmt.Fprintf(&b, " (exit %d)", e.ExitCode)
	}
	if e.APIStatus != 0 {
		fmt.Fprintf(&b, " (api status %d)", e.APIStatus)
	}
	if e.Subtype != "" && e.Subtype != "success" {
		fmt.Fprintf(&b, " [%s]", e.Subtype)
	}
	if e.Message != "" {
		b.WriteString(": ")
		b.WriteString(e.Message)
	}
	return b.String()
}

// Unwrap lets errors.Is classify the error with the sentinels above.
func (e *ResultError) Unwrap() error { return e.kind }

// Client runs requests through the CLI with a concurrency cap.
type Client struct {
	cfg   Config
	slots chan struct{}
	sleep func(context.Context, time.Duration) error
}

// New returns a Client with defaults applied.
func New(cfg Config) *Client {
	if cfg.Binary == "" {
		cfg.Binary = DefaultBinary
	}
	if cfg.MaxTurns <= 0 {
		cfg.MaxTurns = DefaultMaxTurns
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = DefaultTimeout
	}
	if cfg.GracePeriod <= 0 {
		cfg.GracePeriod = DefaultGracePeriod
	}
	if cfg.MaxConcurrent <= 0 {
		cfg.MaxConcurrent = DefaultMaxConcurrent
	}
	if cfg.MaxRetries == 0 {
		cfg.MaxRetries = DefaultMaxRetries
	}
	if cfg.MaxRetries < 0 {
		cfg.MaxRetries = 0
	}
	if cfg.RetryBackoff <= 0 {
		cfg.RetryBackoff = DefaultRetryBackoff
	}
	return &Client{
		cfg:   cfg,
		slots: make(chan struct{}, cfg.MaxConcurrent),
		sleep: sleepCtx,
	}
}

// Config returns the effective configuration after defaults.
func (c *Client) Config() Config { return c.cfg }

// Available reports whether the CLI binary resolves on PATH and its --help
// lists every isolation option Run relies on. It starts the CLI once, with
// the same environment allowlist as Run, and makes no model call.
func (c *Client) Available() error {
	path, err := exec.LookPath(c.cfg.Binary)
	if err != nil {
		return fmt.Errorf("claude CLI %q not found: %w", c.cfg.Binary, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "--help")
	cmd.Dir = os.TempDir()
	cmd.Env = childEnv(os.Environ())
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("claude CLI %q: run --help: %w", path, err)
	}
	var missing []string
	for _, flag := range requiredFlags {
		if !helpLists(out, flag) {
			missing = append(missing, flag)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("%w: %q does not list %s; update Claude Code",
			ErrUnsupportedCLI, path, strings.Join(missing, ", "))
	}
	return nil
}

// helpLists reports whether a help text has an option line for flag: a line
// indented by at most four spaces whose option names, separated by ", ",
// include flag. Wrapped description lines are indented to the description
// column (six or more spaces), so a flag that only starts one of them does
// not count.
func helpLists(help []byte, flag string) bool {
	re := regexp.MustCompile(`(?m)^ {0,4}(?:-{1,2}[A-Za-z][\w-]*, )*` + regexp.QuoteMeta(flag) + `(?:[ =<\[,]|\r\n|$)`)
	return re.Match(help)
}

// Run sends req to the CLI and returns its structured output. Rate-limit
// errors are retried with exponential backoff, without holding a concurrency
// slot while waiting; every other failure is returned immediately.
func (c *Client) Run(ctx context.Context, req Request) (*Result, error) {
	if len(bytes.TrimSpace(req.Schema)) == 0 {
		return nil, errors.New("claudecli: Request.Schema is required")
	}
	if !json.Valid(req.Schema) {
		return nil, errors.New("claudecli: Request.Schema is not valid JSON")
	}

	backoff := c.cfg.RetryBackoff
	for attempt := 1; ; attempt++ {
		res, err := c.runInSlot(ctx, req)
		if err == nil {
			res.Attempts = attempt
			return res, nil
		}
		if !errors.Is(err, ErrRateLimited) || attempt > c.cfg.MaxRetries {
			return nil, err
		}
		if serr := c.sleep(ctx, backoff); serr != nil {
			return nil, fmt.Errorf("%w (retry aborted: %w)", err, serr)
		}
		backoff *= 2
	}
}

func (c *Client) runInSlot(ctx context.Context, req Request) (*Result, error) {
	select {
	case c.slots <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-c.slots }()
	// Cancellation and admission can be ready at the same time.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return c.runOnce(ctx, req)
}

// cliResult is the subset of `claude -p --output-format json` we read.
type cliResult struct {
	Type             string          `json:"type"`
	Subtype          string          `json:"subtype"`
	IsError          bool            `json:"is_error"`
	Result           string          `json:"result"`
	APIErrorStatus   *int            `json:"api_error_status"`
	StructuredOutput json.RawMessage `json:"structured_output"`
	TotalCostUSD     *float64        `json:"total_cost_usd"`
	NumTurns         int             `json:"num_turns"`
}

func (c *Client) runOnce(ctx context.Context, req Request) (*Result, error) {
	workDir, err := os.MkdirTemp("", "claudecli-")
	if err != nil {
		return nil, fmt.Errorf("claudecli: create work dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(workDir) }()

	// The prompt, system prompt and output files live outside the working
	// directory so the CLI's cwd stays empty. Files rather than pipes: a
	// process the CLI leaves running cannot hold Wait open on a pipe.
	ioDir, err := os.MkdirTemp("", "claudecli-io-")
	if err != nil {
		return nil, fmt.Errorf("claudecli: create io dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(ioDir) }()

	args := c.args(string(req.Schema))
	if req.SystemPrompt != "" {
		sysPath := filepath.Join(ioDir, "system-prompt.md")
		if err := os.WriteFile(sysPath, []byte(req.SystemPrompt), 0o600); err != nil {
			return nil, fmt.Errorf("claudecli: write system prompt: %w", err)
		}
		args = append(args, "--system-prompt-file", sysPath)
	}
	stdin, err := writeAndOpen(filepath.Join(ioDir, "prompt"), req.Prompt)
	if err != nil {
		return nil, err
	}
	defer func() { _ = stdin.Close() }()
	stdout, err := os.Create(filepath.Join(ioDir, "stdout"))
	if err != nil {
		return nil, fmt.Errorf("claudecli: create stdout file: %w", err)
	}
	defer func() { _ = stdout.Close() }()
	stderr, err := os.Create(filepath.Join(ioDir, "stderr"))
	if err != nil {
		return nil, fmt.Errorf("claudecli: create stderr file: %w", err)
	}
	defer func() { _ = stderr.Close() }()

	runCtx, cancel := context.WithTimeout(ctx, c.cfg.Timeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, c.cfg.Binary, args...)
	cmd.Dir = workDir
	cmd.Env = childEnv(os.Environ())
	cmd.Stdin = stdin
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	startOwnGroup(cmd)
	cmd.Cancel = func() error { return interruptGroup(cmd.Process) }
	// After the interrupt, Wait kills the direct child once WaitDelay passes.
	cmd.WaitDelay = c.cfg.GracePeriod

	runErr := cmd.Run()
	if cmd.Process != nil {
		// Reap anything the CLI left behind: grandchildren that ignored
		// the interrupt, or background processes after a clean exit.
		killGroup(cmd.Process)
	}

	if errors.Is(runCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
		return nil, fmt.Errorf("%w after %s", ErrTimeout, c.cfg.Timeout)
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	outBytes, err := readLimited(stdout.Name())
	if err != nil {
		return nil, err
	}
	errBytes, err := readLimited(stderr.Name())
	if err != nil {
		return nil, err
	}
	return c.interpret(runErr, outBytes, string(errBytes))
}

func writeAndOpen(path, content string) (*os.File, error) {
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		return nil, fmt.Errorf("claudecli: write prompt: %w", err)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("claudecli: open prompt: %w", err)
	}
	return f, nil
}

func readLimited(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("claudecli: read output: %w", err)
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, maxOutputBytes))
	if err != nil {
		return nil, fmt.Errorf("claudecli: read output: %w", err)
	}
	return b, nil
}

// interpret turns a finished CLI process into a Result or a classified error.
// A non-zero exit with a parsable JSON result is classified from that result,
// so API errors such as rate limits keep their status.
func (c *Client) interpret(runErr error, stdout []byte, stderr string) (*Result, error) {
	exitCode := 0
	if runErr != nil {
		var exitErr *exec.ExitError
		if !errors.As(runErr, &exitErr) {
			return nil, fmt.Errorf("claudecli: run %s: %w", c.cfg.Binary, runErr)
		}
		exitCode = exitErr.ExitCode()
	}

	var out cliResult
	if err := json.Unmarshal(bytes.TrimSpace(stdout), &out); err != nil || out.Type != "result" {
		if exitCode != 0 {
			return nil, &ResultError{ExitCode: exitCode, Message: tail(stderr, 500)}
		}
		return nil, fmt.Errorf("claudecli: unparsable CLI output: %s", tail(string(stdout), 200))
	}

	if out.IsError || exitCode != 0 || strings.HasPrefix(out.Subtype, "error") {
		re := &ResultError{
			Subtype:  out.Subtype,
			Message:  tail(out.Result, 500),
			ExitCode: exitCode,
		}
		if out.APIErrorStatus != nil {
			re.APIStatus = *out.APIErrorStatus
		}
		diagnostic := out.Result
		if re.Message == "" {
			diagnostic = stderr
			re.Message = tail(diagnostic, 500)
		}
		re.kind = classify(out.Subtype, re.APIStatus, diagnostic)
		return nil, re
	}

	trimmed := bytes.TrimSpace(out.StructuredOutput)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, ErrNoStructuredOutput
	}

	result := &Result{Structured: trimmed, NumTurns: out.NumTurns}
	if out.TotalCostUSD != nil && *out.TotalCostUSD >= 0 {
		result.CostUSD = *out.TotalCostUSD
		result.CostReported = true
	}
	return result, nil
}

// args builds the fixed flag set. The prompt is sent on stdin.
func (c *Client) args(schema string) []string {
	args := []string{
		"-p",
		"--output-format", "json",
		"--json-schema", schema,
		"--max-turns", fmt.Sprint(c.cfg.MaxTurns),
		"--tools", "",
		"--safe-mode",
		// Only project settings, and the cwd is an empty temp dir, so no
		// settings file the user controls is loaded. The login still works.
		"--setting-sources", "project",
		"--strict-mcp-config",
		"--disable-slash-commands",
		"--no-session-persistence",
	}
	if c.cfg.Model != "" {
		args = append(args, "--model", c.cfg.Model)
	}
	if c.cfg.Effort != "" {
		args = append(args, "--effort", c.cfg.Effort)
	}
	return args
}

// allowedEnv is every variable the CLI may inherit: what the OS, a version
// manager shim and the login need, plus network proxy and CA settings.
// Anything else, including API keys, provider and endpoint overrides,
// custom headers, model overrides and parent-session variables, is dropped.
var allowedEnv = map[string]bool{
	"PATH": true, "HOME": true, "USER": true, "LOGNAME": true, "SHELL": true,
	"TMPDIR": true, "TERM": true, "LANG": true,
	"HTTP_PROXY": true, "HTTPS_PROXY": true, "NO_PROXY": true, "ALL_PROXY": true,
	"http_proxy": true, "https_proxy": true, "no_proxy": true, "all_proxy": true,
	"NODE_EXTRA_CA_CERTS": true, "SSL_CERT_FILE": true, "SSL_CERT_DIR": true,
	"CLAUDE_CONFIG_DIR": true, "CLAUDE_CODE_OAUTH_TOKEN": true,
	// Windows names, matched case-insensitively there.
	"SYSTEMROOT": true, "SYSTEMDRIVE": true, "WINDIR": true, "COMSPEC": true,
	"PATHEXT": true, "USERPROFILE": true, "USERNAME": true, "APPDATA": true,
	"LOCALAPPDATA": true, "TEMP": true, "TMP": true,
}

// childEnv keeps only the allowlisted variables and LC_* locale settings.
func childEnv(environ []string) []string {
	out := make([]string, 0, len(environ))
	for _, kv := range environ {
		name, _, _ := strings.Cut(kv, "=")
		key := name
		if runtime.GOOS == "windows" {
			key = strings.ToUpper(name)
		}
		if allowedEnv[key] || strings.HasPrefix(key, "LC_") {
			out = append(out, kv)
		}
	}
	return out
}

// classify maps a CLI error result to a sentinel, or nil.
func classify(subtype string, status int, msg string) error {
	m := strings.ToLower(msg)
	switch {
	case subtype == "error_max_turns":
		return ErrMaxTurns
	case strings.Contains(m, "usage limit") || strings.Contains(m, "hit your limit") ||
		(strings.Contains(m, "limit") && strings.Contains(m, "resets")):
		// A subscription cap resets hours later: retrying only burns time.
		return ErrUsageLimit
	case status == 429 || status == 529 ||
		strings.Contains(m, "rate limit") || strings.Contains(m, "rate_limit") ||
		strings.Contains(m, "overloaded"):
		return ErrRateLimited
	}
	return nil
}

func tail(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return "..." + s[len(s)-n:]
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
