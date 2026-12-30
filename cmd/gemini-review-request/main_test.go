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

			log, out, err := runAgainst(t, server.URL, "gemini-test", testKey)
			if got := calls.Load(); got != tc.calls {
				t.Errorf("called Google %d times, want %d", got, tc.calls)
			}
			if !strings.Contains(log, tc.log) {
				t.Errorf("log lacks %q:\n%s", tc.log, log)
			}
			if strings.Contains(log, testKey) || strings.Contains(log, "\n::") {
				t.Errorf("log holds the key or a workflow command:\n%s", log)
			}
			if tc.failure == "" {
				if err != nil || out != review {
					t.Errorf("got review %q, error %v", out, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.failure) || strings.Contains(err.Error(), testKey) {
				t.Errorf("error is %v, want one with %q", err, tc.failure)
			}
			if out != "" {
				t.Errorf("a failure left a review to post: %q", out)
			}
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

	_, out, err := runAgainst(t, server.URL, "gemini-test", testKey)
	if err == nil || !strings.Contains(err.Error(), "not repeated") || out != "" || calls.Load() != 1 {
		t.Errorf("got %q, %v after %d calls", out, err, calls.Load())
	}
}

func TestReviewNeedsItsSettings(t *testing.T) {
	for name, tc := range map[string]struct{ model, key string }{
		"no key":        {"gemini-test", ""},
		"no model":      {"", testKey},
		"path in model": {"../files", testKey},
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("Google was called") }))
			defer server.Close()
			if _, out, err := runAgainst(t, server.URL, tc.model, tc.key); err == nil || out != "" {
				t.Errorf("got %q, %v", out, err)
			}
		})
	}
	if err := run(t.Context(), client{}, "", "out"); err == nil {
		t.Error("a missing --request passed")
	}
}

// runAgainst returns the log, the review file's text ("" when there is no
// file) and the error.
func runAgainst(t *testing.T, base, model, key string) (string, string, error) {
	t.Helper()
	dir := t.TempDir()
	request, out := filepath.Join(dir, "request.json"), filepath.Join(dir, "review.md")
	if err := os.WriteFile(request, []byte(`{"contents":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	c := client{base: base, key: key, model: model, http: newHTTPClient(time.Second), attempts: 4, wait: time.Millisecond, log: &log}
	runErr := run(t.Context(), c, request, out)
	review, err := os.ReadFile(out)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return log.String(), string(review), runErr
}
