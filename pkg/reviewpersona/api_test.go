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

// TestCallMessagesAPIUsesOnlyTheKeyAndEndpointItNames checks the exported
// wrapper, not the helper behind it: with a bearer token and another base URL
// left in the environment for other tools, the call still goes to the
// configured endpoint with the API key alone (REVIEWPERSONA-13).
func TestCallMessagesAPIUsesOnlyTheKeyAndEndpointItNames(t *testing.T) {
	var gotKey, gotAuth string
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotKey, gotAuth = r.Header.Get("X-Api-Key"), r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(message("end_turn", "answer")))
	}))
	t.Cleanup(endpoint.Close)
	decoyHit := false
	decoy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		decoyHit = true
		w.WriteHeader(http.StatusTeapot)
	}))
	t.Cleanup(decoy.Close)

	old := messagesAPIBaseURL
	messagesAPIBaseURL = endpoint.URL + "/"
	t.Cleanup(func() { messagesAPIBaseURL = old })
	t.Setenv(APIKeyEnv, "test-key")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "test-token")
	t.Setenv("ANTHROPIC_BASE_URL", decoy.URL)

	got, err := CallMessagesAPI(context.Background(), "m", "s", "u")
	if err != nil || got != "answer" {
		t.Fatalf("CallMessagesAPI = %q, %v", got, err)
	}
	if decoyHit {
		t.Error("the call followed ANTHROPIC_BASE_URL")
	}
	if gotKey != "test-key" || gotAuth != "" {
		t.Errorf("sent x-api-key %q and Authorization %q, want the key alone", gotKey, gotAuth)
	}
}

// TestCallMessagesAPIWithoutAKeySendsNothing: called directly with an
// empty or blank key, the wrapper reports refused credentials before any
// request; a caller that already gave up gets its cancellation instead
// (REVIEWPERSONA-17).
func TestCallMessagesAPIWithoutAKeySendsNothing(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(message("end_turn", "answer")))
	}))
	t.Cleanup(srv.Close)
	old := messagesAPIBaseURL
	messagesAPIBaseURL = srv.URL + "/"
	t.Cleanup(func() { messagesAPIBaseURL = old })

	for _, key := range []string{"", "  \t"} {
		t.Setenv(APIKeyEnv, key)
		if _, err := CallMessagesAPI(context.Background(), "m", "s", "u"); !errors.Is(err, ErrCredentials) {
			t.Errorf("key %q gave %v, want ErrCredentials", key, err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := CallMessagesAPI(ctx, "m", "s", "u"); !errors.Is(err, context.Canceled) || errors.Is(err, ErrCredentials) {
			t.Errorf("cancelled call with key %q gave %v, want only the cancellation", key, err)
		}
	}
	if hits != 0 {
		t.Errorf("%d requests went out without a key", hits)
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
