package claudecli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const testSchema = `{"type":"object","properties":{"answer":{"type":"string"}},"required":["answer"]}`

// installFakeClaude writes a POSIX shell script named "claude" into a temp
// directory, puts that directory first on PATH, and returns a directory where
// the script records its argv, cwd, stdin and environment.
func installFakeClaude(t *testing.T, body string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake claude executable is a POSIX shell script")
	}
	binDir := t.TempDir()
	recDir := t.TempDir()
	script := "#!/bin/sh\n" +
		"REC=" + recDir + "\n" +
		"printf '%s\\n' \"$@\" > \"$REC/args\"\n" +
		"pwd -P > \"$REC/cwd\"\n" +
		"ls -A > \"$REC/cwd-contents\"\n" +
		"env > \"$REC/env\"\n" +
		"cat > \"$REC/stdin\"\n" +
		body + "\n"
	if err := os.WriteFile(filepath.Join(binDir, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return recDir
}

func readRec(t *testing.T, recDir, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(recDir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func noSleep(context.Context, time.Duration) error { return nil }

func TestRunSuccess(t *testing.T) {
	rec := installFakeClaude(t, `while [ "$#" -gt 0 ]; do
  if [ "$1" = --system-prompt-file ]; then
    echo "$2" > "$REC/system-path"
    cat "$2" > "$REC/system"
    break
  fi
  shift
done
cat <<'EOF'
{"type":"result","subtype":"success","is_error":false,"result":"{\"answer\":\"ok\"}","structured_output":{"answer":"ok"},"total_cost_usd":0.01,"num_turns":2,"api_error_status":null}
EOF`)
	t.Setenv("ANTHROPIC_API_KEY", "sk-test-should-not-leak")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "bearer-should-not-leak")
	t.Setenv("CLAUDECODE", "1")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "parent-session")
	t.Setenv("CLAUDE_CODE_USE_VERTEX", "1")
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "oauth-kept")
	t.Setenv("ANTHROPIC_BASE_URL", "http://gateway.invalid")
	t.Setenv("ANTHROPIC_CUSTOM_HEADERS", "X-Leak: 1")
	t.Setenv("ANTHROPIC_MODEL", "parent-model")
	t.Setenv("ANTHROPIC_VERTEX_PROJECT_ID", "parent-project")
	t.Setenv("AI_AGENT", "parent-agent")
	t.Setenv("HTTPS_PROXY", "http://proxy.invalid:3128")

	c := New(Config{Model: "haiku", Effort: "low"})
	res, err := c.Run(context.Background(), Request{
		Prompt:       "review this",
		SystemPrompt: "you are a reviewer",
		Schema:       json.RawMessage(testSchema),
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	var got struct{ Answer string }
	if err := json.Unmarshal(res.Structured, &got); err != nil || got.Answer != "ok" {
		t.Fatalf("structured = %s, err %v", res.Structured, err)
	}
	if res.NumTurns != 2 || res.CostUSD != 0.01 || res.Attempts != 1 {
		t.Errorf("result metadata = %+v", res)
	}

	args := strings.Split(strings.TrimSpace(readRec(t, rec, "args")), "\n")
	for _, want := range []string{"-p", "--safe-mode", "--strict-mcp-config", "--disable-slash-commands", "--no-session-persistence", "--system-prompt-file"} {
		if !slices.Contains(args, want) {
			t.Errorf("args missing %s: %q", want, args)
		}
	}
	assertFlagValue(t, args, "--output-format", "json")
	assertFlagValue(t, args, "--json-schema", testSchema)
	assertFlagValue(t, args, "--model", "haiku")
	assertFlagValue(t, args, "--effort", "low")
	assertFlagValue(t, args, "--max-turns", "5")
	assertFlagValue(t, args, "--setting-sources", "project")
	assertFlagValue(t, args, "--tools", "")
	if slices.Contains(args, "--bare") {
		t.Error("--bare must not be used: it ignores the subscription login")
	}
	if strings.Contains(strings.Join(args, " "), "you are a reviewer") {
		t.Error("system prompt leaked to process arguments")
	}
	if got := readRec(t, rec, "system"); got != "you are a reviewer" {
		t.Errorf("system prompt = %q", got)
	}
	systemPath := strings.TrimSpace(readRec(t, rec, "system-path"))
	if _, err := os.Stat(filepath.Dir(systemPath)); !os.IsNotExist(err) {
		t.Errorf("temporary prompt directory not removed: %v", err)
	}
	if slices.Contains(args, "review this") {
		t.Error("prompt must go on stdin, not argv")
	}
	if got := readRec(t, rec, "stdin"); got != "review this" {
		t.Errorf("stdin = %q", got)
	}
	if got := strings.TrimSpace(readRec(t, rec, "cwd-contents")); got != "" {
		t.Errorf("cwd should be empty, has %q", got)
	}
	if _, err := os.Stat(strings.TrimSpace(readRec(t, rec, "cwd"))); !os.IsNotExist(err) {
		t.Errorf("temp cwd not removed: %v", err)
	}

	env := readRec(t, rec, "env")
	for _, banned := range []string{
		"ANTHROPIC_API_KEY=", "ANTHROPIC_AUTH_TOKEN=", "CLAUDECODE=", "CLAUDE_CODE_SESSION_ID=",
		"CLAUDE_CODE_USE_VERTEX=", "ANTHROPIC_BASE_URL=", "ANTHROPIC_CUSTOM_HEADERS=",
		"ANTHROPIC_MODEL=", "ANTHROPIC_VERTEX_PROJECT_ID=", "AI_AGENT=",
	} {
		if strings.Contains(env, banned) {
			t.Errorf("child env leaked %s", banned)
		}
	}
	for _, kept := range []string{"CLAUDE_CODE_OAUTH_TOKEN=oauth-kept", "HTTPS_PROXY=http://proxy.invalid:3128"} {
		if !strings.Contains(env, kept) {
			t.Errorf("child env dropped %s", kept)
		}
	}
}

func assertFlagValue(t *testing.T, args []string, flag, want string) {
	t.Helper()
	i := slices.Index(args, flag)
	if i < 0 || i+1 >= len(args) {
		t.Errorf("flag %s missing in %q", flag, args)
		return
	}
	if args[i+1] != want {
		t.Errorf("flag %s = %q, want %q", flag, args[i+1], want)
	}
}

func TestRunIsError(t *testing.T) {
	installFakeClaude(t, `cat <<'EOF'
{"type":"result","subtype":"success","is_error":true,"result":"There's an issue with the selected model.","api_error_status":404,"structured_output":null}
EOF
exit 1`)
	c := New(Config{})
	c.sleep = noSleep
	_, err := c.Run(context.Background(), Request{Prompt: "x", Schema: json.RawMessage(testSchema)})
	var re *ResultError
	if !errors.As(err, &re) {
		t.Fatalf("want *ResultError, got %v", err)
	}
	if re.APIStatus != 404 || re.ExitCode != 1 || !strings.Contains(re.Message, "selected model") {
		t.Errorf("ResultError = %+v", re)
	}
	if errors.Is(err, ErrRateLimited) {
		t.Error("404 must not be classified as rate limited")
	}
}

func TestRunMissingStructuredOutput(t *testing.T) {
	installFakeClaude(t, `cat <<'EOF'
{"type":"result","subtype":"success","is_error":false,"result":"plain text answer","num_turns":1}
EOF`)
	c := New(Config{})
	_, err := c.Run(context.Background(), Request{Prompt: "x", Schema: json.RawMessage(testSchema)})
	if !errors.Is(err, ErrNoStructuredOutput) {
		t.Fatalf("want ErrNoStructuredOutput, got %v", err)
	}
}

func TestRunNullStructuredOutput(t *testing.T) {
	installFakeClaude(t, `echo '{"type":"result","subtype":"success","is_error":false,"structured_output":null}'`)
	_, err := New(Config{}).Run(context.Background(), Request{Prompt: "x", Schema: json.RawMessage(testSchema)})
	if !errors.Is(err, ErrNoStructuredOutput) {
		t.Fatalf("want ErrNoStructuredOutput, got %v", err)
	}
}

func TestRunTimeoutHonorsInterrupt(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake claude executable is a POSIX shell script")
	}
	// No recording preamble: the shell must exec sleep before SIGINT arrives,
	// or a shell busy with a foreground child may survive the interrupt.
	binDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, "claude"), []byte("#!/bin/sh\nexec sleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	c := New(Config{Timeout: 500 * time.Millisecond, GracePeriod: 20 * time.Second})
	start := time.Now()
	_, err := c.Run(context.Background(), Request{Prompt: "x", Schema: json.RawMessage(testSchema)})
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("want ErrTimeout, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Errorf("SIGINT was not delivered; took %s", elapsed)
	}
}

func TestRunNonZeroExitWithoutJSON(t *testing.T) {
	installFakeClaude(t, `echo "error: unknown option '--safe-mode'" >&2; exit 2`)
	_, err := New(Config{}).Run(context.Background(), Request{Prompt: "x", Schema: json.RawMessage(testSchema)})
	var re *ResultError
	if !errors.As(err, &re) {
		t.Fatalf("want *ResultError, got %v", err)
	}
	if re.ExitCode != 2 || !strings.Contains(re.Message, "unknown option") {
		t.Errorf("ResultError = %+v", re)
	}
}

func TestRunRetriesRateLimit(t *testing.T) {
	counter := filepath.Join(t.TempDir(), "count")
	installFakeClaude(t, `n=$(cat "`+counter+`" 2>/dev/null || echo 0); n=$((n+1)); echo $n > "`+counter+`"
if [ "$n" -lt 3 ]; then
  echo '{"type":"result","subtype":"success","is_error":true,"result":"API Error: rate limit exceeded","api_error_status":429}'
  exit 1
fi
echo '{"type":"result","subtype":"success","is_error":false,"structured_output":{"answer":"ok"}}'`)
	c := New(Config{MaxRetries: 2, RetryBackoff: 3 * time.Second})
	var waits []time.Duration
	c.sleep = func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
	res, err := c.Run(context.Background(), Request{Prompt: "x", Schema: json.RawMessage(testSchema)})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Attempts != 3 || !slices.Equal(waits, []time.Duration{3 * time.Second, 6 * time.Second}) {
		t.Errorf("attempts = %d, waits = %v", res.Attempts, waits)
	}
}

func TestRunRetryStops(t *testing.T) {
	for _, tc := range []struct {
		name    string
		retries int
	}{
		{"disabled", -1},
		{"cancel during backoff", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := installFakeClaude(t, `echo attempt >> "$REC/attempts"
echo '{"type":"result","is_error":true,"result":"Overloaded","api_error_status":529}'
exit 1`)
			c := New(Config{MaxRetries: tc.retries})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			c.sleep = func(ctx context.Context, _ time.Duration) error {
				if tc.retries < 0 {
					t.Fatal("disabled retries must not wait")
				}
				cancel()
				return ctx.Err()
			}
			_, err := c.Run(ctx, Request{Prompt: "x", Schema: json.RawMessage(testSchema)})
			if !errors.Is(err, ErrRateLimited) || errors.Is(err, context.Canceled) != (tc.retries > 0) {
				t.Errorf("missing rate limit or wrong cancellation result: %v", err)
			}
			if got := readRec(t, rec, "attempts"); got != "attempt\n" {
				t.Errorf("expected a single request, got %q", got)
			}
		})
	}
}

func TestCancelledRequestNeedsNoWorkingDirectory(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "absent"))
	client := New(Config{})
	for range 32 {
		_, err := client.Run(ctx, Request{Prompt: "x", Schema: json.RawMessage(testSchema)})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("a request canceled before admission must not require temporary storage: %v", err)
		}
	}
}

func TestRunClassifiesCLIStderr(t *testing.T) {
	for _, tc := range []struct {
		message string
		want    error
	}{
		{"usage limit reached", ErrUsageLimit},
		{"API overloaded", ErrRateLimited},
	} {
		t.Run(tc.message, func(t *testing.T) {
			installFakeClaude(t, `echo '{"type":"result","is_error":true,"result":" "}'
echo '`+tc.message+`' >&2
exit 1`)
			_, err := New(Config{MaxRetries: -1}).Run(t.Context(), Request{Prompt: "x", Schema: json.RawMessage(testSchema)})
			if !errors.Is(err, tc.want) {
				t.Fatalf("expected %v for stderr-only error, got %v", tc.want, err)
			}
		})
	}
}

func TestRunMaxTurns(t *testing.T) {
	// Newer CLIs set is_error; older ones only set the subtype. Both count.
	for _, isError := range []string{"true", "false"} {
		t.Run("is_error="+isError, func(t *testing.T) {
			installFakeClaude(t, `echo '{"type":"result","subtype":"error_max_turns","is_error":`+isError+`,"num_turns":5}'`)
			c := New(Config{})
			c.sleep = func(context.Context, time.Duration) error { t.Error("max turns must not be retried"); return nil }
			_, err := c.Run(context.Background(), Request{Prompt: "x", Schema: json.RawMessage(testSchema)})
			var re *ResultError
			if !errors.Is(err, ErrMaxTurns) || !errors.As(err, &re) || re.Subtype != "error_max_turns" {
				t.Fatalf("want ErrMaxTurns ResultError, got %v", err)
			}
		})
	}
}

func TestRunUsageLimitIsNotRetried(t *testing.T) {
	installFakeClaude(t, `echo '{"type":"result","subtype":"success","is_error":true,"result":"You have hit your rate limit. Resets 3pm","api_error_status":429}'; exit 1`)
	c := New(Config{MaxRetries: 2})
	c.sleep = func(context.Context, time.Duration) error { t.Error("usage limit must not be retried"); return nil }
	_, err := c.Run(context.Background(), Request{Prompt: "x", Schema: json.RawMessage(testSchema)})
	if !errors.Is(err, ErrUsageLimit) || errors.Is(err, ErrRateLimited) {
		t.Fatalf("want ErrUsageLimit only, got %v", err)
	}
	if !strings.Contains(err.Error(), "usage limit reached") {
		t.Errorf("error should say usage limit: %v", err)
	}
}

func TestRunReleasesSlotDuringBackoff(t *testing.T) {
	counter := filepath.Join(t.TempDir(), "count")
	installFakeClaude(t, `n=$(cat "`+counter+`" 2>/dev/null || echo 0); n=$((n+1)); echo $n > "`+counter+`"
if [ "$n" -eq 1 ]; then
  echo '{"type":"result","subtype":"success","is_error":true,"result":"Overloaded","api_error_status":529}'
  exit 1
fi
echo '{"type":"result","subtype":"success","is_error":false,"structured_output":{"answer":"ok"}}'`)
	c := New(Config{MaxConcurrent: 1, MaxRetries: 1})
	var nested atomic.Bool
	c.sleep = func(ctx context.Context, _ time.Duration) error {
		if !nested.CompareAndSwap(false, true) {
			return nil
		}
		// With one slot, this call can only run if the retrying call
		// released its slot before sleeping.
		short, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if _, err := c.Run(short, Request{Prompt: "y", Schema: json.RawMessage(testSchema)}); err != nil {
			t.Errorf("second request blocked during backoff: %v", err)
		}
		return nil
	}
	res, err := c.Run(context.Background(), Request{Prompt: "x", Schema: json.RawMessage(testSchema)})
	if err != nil || res.Attempts != 2 {
		t.Fatalf("res %+v err %v", res, err)
	}
}

func TestRunRateLimitExhausted(t *testing.T) {
	installFakeClaude(t, `echo '{"type":"result","subtype":"success","is_error":true,"result":"Overloaded","api_error_status":529}'; exit 1`)
	c := New(Config{MaxRetries: 1})
	c.sleep = noSleep
	_, err := c.Run(context.Background(), Request{Prompt: "x", Schema: json.RawMessage(testSchema)})
	if !errors.Is(err, ErrRateLimited) {
		t.Fatalf("want ErrRateLimited, got %v", err)
	}
}

func TestRunRequiresSchema(t *testing.T) {
	if _, err := New(Config{}).Run(context.Background(), Request{Prompt: "x"}); err == nil {
		t.Fatal("want error for missing schema")
	}
	if _, err := New(Config{}).Run(context.Background(), Request{Prompt: "x", Schema: json.RawMessage("{")}); err == nil {
		t.Fatal("want error for invalid schema")
	}
}

func TestRunConcurrencyCap(t *testing.T) {
	lockDir := t.TempDir()
	// Each call records the peak number of simultaneous runs.
	installFakeClaude(t, `d="`+lockDir+`"; touch "$d/run.$$"; n=$(ls "$d" | grep -c '^run\.'); echo $n >> "$d/peaks"; sleep 0.3; rm -f "$d/run.$$"
echo '{"type":"result","subtype":"success","is_error":false,"structured_output":{"answer":"ok"}}'`)
	c := New(Config{MaxConcurrent: 2})
	errs := make(chan error, 5)
	for range 5 {
		go func() {
			_, err := c.Run(context.Background(), Request{Prompt: "x", Schema: json.RawMessage(testSchema)})
			errs <- err
		}()
	}
	for range 5 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	peaks := strings.Fields(readFile(t, filepath.Join(lockDir, "peaks")))
	for _, p := range peaks {
		if p != "1" && p != "2" {
			t.Fatalf("concurrency exceeded cap: peaks %v", peaks)
		}
	}
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestChildEnv(t *testing.T) {
	keep := []string{
		"PATH=/bin", "HOME=/h", "USER=u", "LOGNAME=u", "SHELL=/bin/zsh", "TMPDIR=/t", "TERM=xterm",
		"LANG=en_US.UTF-8", "LC_ALL=C", "LC_CTYPE=UTF-8",
		"HTTP_PROXY=p", "HTTPS_PROXY=p", "NO_PROXY=n", "ALL_PROXY=p",
		"http_proxy=p", "https_proxy=p", "no_proxy=n", "all_proxy=p",
		"NODE_EXTRA_CA_CERTS=/ca", "SSL_CERT_FILE=/ca", "SSL_CERT_DIR=/ca",
		"CLAUDE_CODE_OAUTH_TOKEN=o", "CLAUDE_CONFIG_DIR=/c",
	}
	drop := []string{
		"ANTHROPIC_API_KEY=k", "ANTHROPIC_AUTH_TOKEN=t", "ANTHROPIC_BASE_URL=u",
		"ANTHROPIC_CUSTOM_HEADERS=h", "ANTHROPIC_MODEL=m", "ANTHROPIC_SMALL_FAST_MODEL=m",
		"ANTHROPIC_DEFAULT_HAIKU_MODEL=m", "ANTHROPIC_VERTEX_PROJECT_ID=v", "CLOUD_ML_REGION=r",
		"AWS_REGION=r", "AWS_PROFILE=p", "AI_AGENT=a", "CLAUDECODE=1", "CLAUDE_PID=9",
		"CLAUDE_EFFORT=high", "CLAUDE_CODE_ENTRYPOINT=cli", "CLAUDE_CODE_USE_BEDROCK=1",
		"CLAUDE_CODE_USE_VERTEX=1", "OPENAI_API_KEY=k", "GITHUB_TOKEN=g", "MAX_THINKING_TOKENS=1",
	}
	got := childEnv(append(slices.Clone(keep), drop...))
	want := keep
	if !slices.Equal(got, want) {
		t.Errorf("childEnv = %q, want %q", got, want)
	}
}

func TestHelpListsOnlyOptionLines(t *testing.T) {
	cases := []struct {
		name, help string
		want       bool
	}{
		{"option with argument", "  --tools <tools...>    Built-in tools\n", true},
		{"bare option", "  --tools               Built-in tools\n", true},
		{"after a short alias", "  -t, --tools <tools>   Built-in tools\n", true},
		{"after a long alias", "  --allowedTools, --tools <tools...>\n", true},
		{"at the end of the line", "  --tools\n      Built-in tools\n", true},
		{"at the end of a CRLF line", "  --tools\r\n      Built-in tools\r\n", true},
		{"carriage return inside a line", "  --tools\r-extra\r\n", false},
		{"wrapped description line", "  --restricted          Restricted mode: add\n" +
			"                        --tools to name them\n", false},
		{"wrapped long-option description", "  --exclude-dynamic-system-prompt-sections\n" +
			"      --tools names what stays\n", false},
		{"mid-line prose", "  --verbose             see --tools\n", false},
		{"longer flag with the same prefix", "  --tools-extra         More tools\n", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := helpLists([]byte(tc.help), "--tools"); got != tc.want {
				t.Errorf("helpLists(%q) = %v, want %v", tc.help, got, tc.want)
			}
		})
	}
}
