package reviewpersona

import (
	"context"
	"errors"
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
	overloaded := `{"type":"error","error":{"type":"overloaded_error","message":"busy"}}`
	if _, err := callMessagesAPI(ctx, "m", "s", "u", apiServer(t, http.StatusServiceUnavailable, overloaded)...); err == nil || errors.Is(err, ErrCredentials) {
		t.Errorf("503 gave %v, want a plain failure", err)
	}
}
