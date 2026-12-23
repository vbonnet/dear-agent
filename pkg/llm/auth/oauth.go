package auth

import "os"

// OAuthEnvVar is the environment variable Claude Code reads a long-lived
// Claude subscription token from. The token comes from `claude setup-token`,
// Anthropic's own sign-in flow for scripts and unattended runs. agm forwards it
// into spawned Claude sessions so they run on the subscription plan.
const OAuthEnvVar = "CLAUDE_CODE_OAUTH_TOKEN"

// OAuthResolver resolves the Claude subscription token that agm forwards to
// Claude Code. It reads CLAUDE_CODE_OAUTH_TOKEN only.
//
// dear-agent never reads, refreshes, or stores Claude Code's own sign-in
// (~/.claude/.credentials.json or the macOS Keychain entry). Anthropic does not
// permit tools to collect, store, or intermediate Claude.ai credentials or
// session tokens; sign-in must complete through Anthropic's own flow. When the
// variable is unset, a spawned `claude` uses its own login unchanged.
//
// The zero value reads the real environment. Getenv exists for test injection.
type OAuthResolver struct {
	// Getenv overrides environment lookup. Nil means os.Getenv.
	Getenv func(string) string
}

// Resolve returns the CLAUDE_CODE_OAUTH_TOKEN value, or "" when it is unset.
func (r OAuthResolver) Resolve() string {
	getenv := r.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	return getenv(OAuthEnvVar)
}

// ResolveOAuthToken returns the CLAUDE_CODE_OAUTH_TOKEN value from the real
// environment, or "" when it is unset. It is the package-level convenience
// wrapper over OAuthResolver for production callers.
func ResolveOAuthToken() string {
	return OAuthResolver{}.Resolve()
}
