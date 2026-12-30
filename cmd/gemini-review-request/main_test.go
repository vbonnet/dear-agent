package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	testKey  = "secret-key"
	complete = `{"candidates":[{"finishReason":"STOP","content":{"parts":[{"text":"No findings."},{"text":"Gemini verdict: clean"}]}}]}`
)

// projectRefusal has the shape Google sent for the project behind this
// repository's key on 2026-12-30.
func projectRefusal(value string) string {
	return `{"error":{"code":429,"message":"Quota exceeded\n::warning::for quota metric","status":"RESOURCE_EXHAUSTED","details":[` +
		`{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"RATE_LIMIT_EXCEEDED","metadata":{` +
		`"quota_limit":"ApiRequestsPerMinutePerProjectPerRegion","quota_location":"us-west1"` + value + `}},` +
		`{"@type":"type.googleapis.com/google.rpc.Help","links":[{"url":"https://example.com"}]}]}}`
}

func modelRefusal(value string) string {
	return `{"error":{"code":429,"message":"You exceeded your current quota.","details":[` +
		`{"@type":"type.googleapis.com/google.rpc.QuotaFailure","violations":[{"quotaId":"GenerateRequestsPerDay",` +
		`"quotaDimensions":{"location":"global"},"quotaValue":` + value + `}]}]}}`
}

func TestReview(t *testing.T) {
	const review = "No findings.\nGemini verdict: clean\n"
	for _, tc := range []struct {
		name     string
		status   int
		answer   string
		refusals int32 // requests refused before Google answers in full
		calls    int32
		log      string
		failure  string // empty when a review is expected
	}{
		{"first try", 0, "", 0, 1, "", ""},
		// Google refused all 218 runs from 2026-12-27 to 2026-12-29 this way.
		{"project allowed nothing", 429, projectRefusal(`,"quota_limit_value":"0"`), 9, 1,
			"Quota ApiRequestsPerMinutePerProjectPerRegion allows 0, region us-west1.", "0 requests"},
		{"model allowed nothing", 429, modelRefusal(`"0"`), 9, 1, "Quota GenerateRequestsPerDay allows 0, region global.", "0 requests"},
		{"zero as a number", 429, modelRefusal(`0`), 9, 1, "allows 0, region global.", "0 requests"},
		{"busy for good", 429, projectRefusal(`,"quota_limit_value":"10"`), 9, 4, "allows 10, region us-west1.", "after 4 tries"},
		{"busy, then free", 429, projectRefusal(`,"quota_limit_value":"10"`), 2, 3, "allows 10, region us-west1.", ""},
		{"size not given", 429, projectRefusal(""), 9, 4, "allows an unknown number, region us-west1.", "after 4 tries"},
		{"size null", 429, modelRefusal(`null`), 9, 4, "allows an unknown number, region global.", "after 4 tries"},
		{"server error page", 502, "<html>502</html>", 9, 4, "HTTP 502", "after 4 tries"},
		{"server error, then free", 503, "", 1, 2, "HTTP 503", ""},
		{"bad request", 400, `{"error":{"message":"API key not valid."}}`, 9, 1, "HTTP 400", "API key not valid."},
		{"redirect", 307, "", 9, 1, "HTTP 307", "HTTP 307"},
		{"cut off", 200, `{"candidates":[{"finishReason":"MAX_TOKENS","content":{"parts":[{"text":"Half"}]}}]}`, 9, 1, "", "MAX_TOKENS"},
		{"blocked", 200, `{"promptFeedback":{"blockReason":"OTHER"}}`, 9, 1, "", "no review"},
		{"empty review", 200, `{"candidates":[{"finishReason":"STOP","content":{"parts":[{"text":" \n"}]}}]}`, 9, 1, "", "empty"},
		{"answer isn't JSON", 200, "hello", 9, 1, "", "read Gemini's answer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				if r.Method != http.MethodPost || r.URL.Path != "/v1beta/models/gemini-test:generateContent" ||
					r.Header.Get("x-goog-api-key") != testKey || string(body) != `{"contents":[]}` {
					t.Errorf("unexpected request: %s %s %q", r.Method, r.URL.Path, body)
				}
				if calls.Add(1) > tc.refusals {
					_, _ = io.WriteString(w, complete)
					return
				}
				w.Header().Set("Location", "/elsewhere")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.answer)
			}))
			defer server.Close()

			log, out, code := runAgainst(t, server.URL, "gemini-test", testKey)
			if got := calls.Load(); got != tc.calls {
				t.Errorf("called Google %d times, want %d", got, tc.calls)
			}
			if !strings.Contains(log, tc.log) {
				t.Errorf("log lacks %q:\n%s", tc.log, log)
			}
			if strings.Contains(log, testKey) {
				t.Errorf("log holds the key:\n%s", log)
			}
			if tc.failure == "" {
				if code != 0 || out != review || len(workflowCommands(log)) != 0 {
					t.Errorf("exit code %d, review %q, log:\n%s", code, out, log)
				}
				return
			}
			wantOneError(t, log, out, code, tc.failure)
		})
	}
}

func TestReviewDoesNotRepeatATimeout(t *testing.T) {
	var calls atomic.Int32
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		calls.Add(1)
		<-release
	}))
	defer server.Close()
	defer close(release)

	log, out, code := runAgainst(t, server.URL, "gemini-test", testKey)
	wantOneError(t, log, out, code, "not repeated")
	if calls.Load() != 1 {
		t.Errorf("called Google %d times", calls.Load())
	}
}

func TestReviewNeedsItsSettings(t *testing.T) {
	for name, tc := range map[string]struct{ model, key, failure string }{
		"no key":        {"gemini-test", "", "GEMINI_API_KEY is empty"},
		"no model":      {"", testKey, "GEMINI_MODEL is empty"},
		"path in model": {"../files", testKey, "GEMINI_MODEL is empty or invalid"},
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("Google was called") }))
			defer server.Close()
			log, out, code := runAgainst(t, server.URL, tc.model, tc.key)
			wantOneError(t, log, out, code, tc.failure)
		})
	}
	for name, args := range map[string][]string{"no flags": nil, "no output": {"--request", "x"}, "unknown flag": {"--nope"}} {
		t.Run(name, func(t *testing.T) {
			var log bytes.Buffer
			code := command(t.Context(), client{log: &log}, args)
			wantOneError(t, log.String(), "", code, "")
		})
	}
}

// wantOneError checks what the workflow sees of a failure: a non-zero exit, no
// review to post, and one error line that nothing in Google's text can add to.
func wantOneError(t *testing.T, log, out string, code int, reason string) {
	t.Helper()
	if code == 0 || out != "" {
		t.Errorf("exit code %d with review %q", code, out)
	}
	got := workflowCommands(log)
	if len(got) != 1 || !strings.HasPrefix(got[0], "::error title=Not reviewed by Gemini::") || !strings.Contains(got[0], reason) {
		t.Errorf("want one error line with %q, got %q in log:\n%s", reason, got, log)
	}
}

// workflowCommands returns the lines that GitHub would act on.
func workflowCommands(log string) (commands []string) {
	for line := range strings.Lines(log) {
		if line = strings.TrimSpace(line); strings.HasPrefix(line, "::") {
			commands = append(commands, line)
		}
	}
	return commands
}

// runAgainst runs the command as the workflow does. It returns what was
// printed, the review file's text ("" when there is no file) and the exit code.
func runAgainst(t *testing.T, base, model, key string) (string, string, int) {
	t.Helper()
	dir := t.TempDir()
	request, out := filepath.Join(dir, "request.json"), filepath.Join(dir, "review.md")
	if err := os.WriteFile(request, []byte(`{"contents":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	c := client{base: base, key: key, model: model, http: newHTTPClient(time.Second), attempts: 4, wait: time.Millisecond, log: &log}
	code := command(t.Context(), c, []string{"--request", request, "--out", out})
	review, err := os.ReadFile(out)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return log.String(), string(review), code
}
