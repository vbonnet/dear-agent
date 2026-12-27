package reviewpersona

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/anthropics/anthropic-sdk-go/option"
)

func apiServer(t *testing.T, status int, body string) []option.RequestOption {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return []option.RequestOption{option.WithBaseURL(srv.URL), option.WithAPIKey("test"), option.WithMaxRetries(0)}
}

func message(stop, text string) string {
	return `{"id":"m","type":"message","role":"assistant","model":"x","stop_reason":"` + stop +
		`","content":[{"type":"text","text":"` + text + `"}],"usage":{"input_tokens":1,"output_tokens":1}}`
}

func TestCallMessagesAPI(t *testing.T) {
	ctx := context.Background()
	got, err := callMessagesAPI(ctx, "m", "s", "u", apiServer(t, http.StatusOK, message("end_turn", "answer"))...)
	if err != nil || got != "answer" {
		t.Errorf("success: %q, %v", got, err)
	}
	if _, err := callMessagesAPI(ctx, "m", "s", "u", apiServer(t, http.StatusOK, message("max_tokens", "cut"))...); err == nil {
		t.Error("a truncated answer was accepted")
	}
	authErr := `{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`
	if _, err := callMessagesAPI(ctx, "m", "s", "u", apiServer(t, http.StatusUnauthorized, authErr)...); !errors.Is(err, ErrCredentials) {
		t.Errorf("401 gave %v, want ErrCredentials", err)
	}
	forbidden := `{"type":"error","error":{"type":"permission_error","message":"key lacks access"}}`
	if _, err := callMessagesAPI(ctx, "m", "s", "u", apiServer(t, http.StatusForbidden, forbidden)...); !errors.Is(err, ErrCredentials) {
		t.Errorf("403 gave %v, want ErrCredentials", err)
	}
	overloaded := `{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`
	if _, err := callMessagesAPI(ctx, "m", "s", "u", apiServer(t, http.StatusServiceUnavailable, overloaded)...); err == nil || errors.Is(err, ErrCredentials) {
		t.Errorf("503 gave %v, want a plain failure", err)
	}
}

// TestAPIReviewCancelledAsItAnswersIsNotRead: the caller cancels just as the
// API backend returns. Neither a good answer nor a refusal is read: the
// review is cancelled, never a pass and never a missing login, and the error
// carries only the cancellation, not the refusal's sentinel
// (REVIEWPERSONA-16). The uncancelled controls behave as usual.
func TestAPIReviewCancelledAsItAnswersIsNotRead(t *testing.T) {
	p, err := Lookup("security-engineer")
	if err != nil {
		t.Fatal(err)
	}
	answers := map[string]func() (string, error){
		"good answer": func() (string, error) { return `{"summary":"fine","findings":[]}`, nil },
		"refusal":     func() (string, error) { return "", fmt.Errorf("%w: 401", ErrCredentials) },
	}
	for name, answer := range answers {
		ctx, cancel := context.WithCancel(context.Background())
		r := Runner{Backends: []Backend{BackendAPI}, CallAPI: func(context.Context, string, string, string) (string, error) {
			defer cancel()
			return answer()
		}}
		_, err := r.Review(ctx, p, "PLAN", "PLAN-design.md", "doc")
		if !errors.Is(err, context.Canceled) || errors.Is(err, ErrNoCredentials) || errors.Is(err, ErrCredentials) {
			t.Errorf("%s cancelled as it returned: got %v, want context.Canceled only", name, err)
		}
		cancel()
	}

	// Controls: the same answers without a cancel.
	ok := Runner{Backends: []Backend{BackendAPI}, CallAPI: func(context.Context, string, string, string) (string, error) { return answers["good answer"]() }}
	if _, err := ok.Review(context.Background(), p, "PLAN", "PLAN-design.md", "doc"); err != nil {
		t.Errorf("good answer without a cancel: %v", err)
	}
	refused := Runner{Backends: []Backend{BackendAPI}, CallAPI: func(context.Context, string, string, string) (string, error) { return answers["refusal"]() }}
	if _, err := refused.Review(context.Background(), p, "PLAN", "PLAN-design.md", "doc"); !errors.Is(err, ErrNoCredentials) {
		t.Errorf("refusal without a cancel: %v, want ErrNoCredentials", err)
	}
}
