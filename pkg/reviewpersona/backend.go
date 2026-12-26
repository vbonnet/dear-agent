package reviewpersona

import (
	"errors"
	"fmt"
	"strings"
)

// Backend is a way to reach a model for a review. It decides cost and
// credentials only; it never changes whether a persona can block.
type Backend string

// Review backends, in the order auto resolution prefers them. OAuth comes
// first because a Claude subscription login costs nothing per call.
const (
	// BackendOAuth runs the Claude Code CLI on the user's subscription login
	// (an interactive login or CLAUDE_CODE_OAUTH_TOKEN).
	BackendOAuth Backend = "oauth"
	// BackendAPI calls the Anthropic Messages API with ANTHROPIC_API_KEY.
	BackendAPI Backend = "api"
	// BackendVertex runs the Claude Code CLI configured for Vertex AI.
	BackendVertex Backend = "vertex"
)

// Environment variables that steer a review.
const (
	// BackendEnv picks backends: unset or "auto" resolves from the
	// environment, "none" turns reviews off on purpose, and a comma list
	// such as "oauth,api" names the backends to try in order.
	BackendEnv = "DEAR_AGENT_REVIEW_BACKEND"
	// ModelEnv overrides the model a review asks for.
	ModelEnv = "DEAR_AGENT_REVIEW_MODEL"
	// OAuthTokenEnv is the long-lived subscription token Claude Code reads.
	OAuthTokenEnv = "CLAUDE_CODE_OAUTH_TOKEN" //nolint:gosec // G101: a variable name, not a credential
	// APIKeyEnv is the Anthropic API key.
	APIKeyEnv = "ANTHROPIC_API_KEY" //nolint:gosec // G101: a variable name, not a credential
)

// claudeCLI is the Claude Code executable the OAuth and Vertex backends run.
const claudeCLI = "claude"

// ErrNoCredentials means no backend had credentials to run a review. It is
// the one failure a caller may treat as "review unavailable" rather than as a
// broken review.
var ErrNoCredentials = errors.New("no review credentials")

// ErrCredentials marks a backend that turned down the credentials it was
// given, such as a Claude Code CLI that is not signed in.
var ErrCredentials = errors.New("review credentials rejected")

// Env is the slice of the process environment resolution reads, so tests
// can supply their own.
type Env struct {
	Getenv   func(string) string
	LookPath func(string) (string, error)
}

func (e Env) has(name string) bool { return strings.TrimSpace(e.Getenv(name)) != "" }

func (e Env) hasCLI() bool {
	if e.LookPath == nil {
		return false
	}
	_, err := e.LookPath(claudeCLI)
	return err == nil
}

func (e Env) available(b Backend) bool {
	switch b {
	case BackendOAuth:
		return e.hasCLI()
	case BackendAPI:
		return e.has(APIKeyEnv)
	case BackendVertex:
		return e.hasCLI() && e.Getenv("CLAUDE_CODE_USE_VERTEX") == "1" &&
			e.has("ANTHROPIC_VERTEX_PROJECT_ID") && e.has("CLOUD_ML_REGION")
	}
	return false
}

// Resolve returns the backends to try, most preferred first. An empty list
// with a nil error means no credentials are configured (or reviews were
// turned off with "none"). An error means the configuration itself is wrong,
// such as an unknown backend name or a named backend that cannot run.
func Resolve(env Env) ([]Backend, error) {
	choice := strings.TrimSpace(strings.ToLower(env.Getenv(BackendEnv)))
	switch choice {
	case "", "auto":
		var out []Backend
		for _, b := range []Backend{BackendOAuth, BackendAPI, BackendVertex} {
			if env.available(b) {
				out = append(out, b)
			}
		}
		return out, nil
	case "none":
		return nil, nil
	}
	var out []Backend
	for name := range strings.SplitSeq(choice, ",") {
		b := Backend(strings.TrimSpace(name))
		switch b {
		case BackendOAuth, BackendAPI, BackendVertex:
		default:
			return nil, fmt.Errorf("%s names unknown backend %q (want auto, none, oauth, api or vertex)", BackendEnv, name)
		}
		if !env.available(b) {
			return nil, fmt.Errorf("%s names %s, but it cannot run here: %s", BackendEnv, b, missing(b))
		}
		out = append(out, b)
	}
	return out, nil
}

func missing(b Backend) string {
	switch b {
	case BackendOAuth:
		return "the claude CLI is not on PATH"
	case BackendAPI:
		return APIKeyEnv + " is not set"
	case BackendVertex:
		return "it needs the claude CLI, CLAUDE_CODE_USE_VERTEX=1, ANTHROPIC_VERTEX_PROJECT_ID and CLOUD_ML_REGION"
	}
	return "unknown backend"
}
