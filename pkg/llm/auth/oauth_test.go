package auth

import (
	"os"
	"path/filepath"
	"testing"
)

func envGetter(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestResolve_ReturnsEnvToken(t *testing.T) {
	r := OAuthResolver{Getenv: envGetter(map[string]string{OAuthEnvVar: "setup-token"})}
	if got := r.Resolve(); got != "setup-token" {
		t.Errorf("Resolve() = %q, want setup-token", got)
	}
}

func TestResolve_EmptyWhenEnvUnset(t *testing.T) {
	r := OAuthResolver{Getenv: envGetter(nil)}
	if got := r.Resolve(); got != "" {
		t.Errorf("Resolve() = %q, want empty", got)
	}
}

// TestResolve_NeverReadsClaudeCredentialsFile pins the ToS boundary: even a
// fresh token in Claude Code's own credentials file is never picked up.
func TestResolve_NeverReadsClaudeCredentialsFile(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	body := `{"claudeAiOauth":{"accessToken":"file-token","expiresAt":0,"refreshToken":"rt"}}`
	if err := os.WriteFile(filepath.Join(home, ".claude", ".credentials.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv(OAuthEnvVar, "")
	if got := ResolveOAuthToken(); got != "" {
		t.Errorf("ResolveOAuthToken() = %q, want empty (credentials file must be ignored)", got)
	}
}

func TestResolveOAuthToken_ReadsRealEnvironment(t *testing.T) {
	t.Setenv(OAuthEnvVar, "env-token")
	if got := ResolveOAuthToken(); got != "env-token" {
		t.Errorf("ResolveOAuthToken() = %q, want env-token", got)
	}
}
