package reviewpersona

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Backend is a way to reach a model for a review. It decides cost and
// credentials only; it never changes whether a persona can block.
type Backend string

// Review backends. Automatic resolution picks one of them (see Resolve);
// the subscription login comes before the API key because it costs nothing
// per call.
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
	// environment to one backend, "none" turns reviews off on purpose, and a
	// comma list such as "oauth,api" names the backends to try in order,
	// which is the only way a review moves from one billing path to another.
	BackendEnv = "DEAR_AGENT_REVIEW_BACKEND"
	// ModelEnv overrides the model a review asks for.
	ModelEnv = "DEAR_AGENT_REVIEW_MODEL"
	// OAuthTokenEnv is the long-lived subscription token Claude Code reads.
	OAuthTokenEnv = "CLAUDE_CODE_OAUTH_TOKEN" //nolint:gosec // G101: a variable name, not a credential
	// APIKeyEnv is the Anthropic API key.
	APIKeyEnv = "ANTHROPIC_API_KEY" //nolint:gosec // G101: a variable name, not a credential
)

// vertexSwitchEnv is Claude Code's own switch for running on Vertex AI.
const vertexSwitchEnv = "CLAUDE_CODE_USE_VERTEX"

// claudeCLI is the Claude Code executable the OAuth and Vertex backends run.
const claudeCLI = "claude"

// ErrNoCredentials means no backend had credentials to run a review. It is
// the one failure a caller may treat as "review unavailable" rather than as a
// broken review.
var ErrNoCredentials = errors.New("no review credentials")

// ErrCredentials marks a backend that turned down the credentials it was
// given, such as a Claude Code CLI that is not signed in.
var ErrCredentials = errors.New("review credentials rejected")

// ErrConfiguredBackendRefused means every backend the user named turned its
// credentials down. Unlike ErrNoCredentials it is a configured reviewer
// failing, which a blocking gate must not treat as a skip.
var ErrConfiguredBackendRefused = errors.New("configured review backend refused its credentials")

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
		return e.hasCLI() && e.Getenv(vertexSwitchEnv) == "1" &&
			e.has("ANTHROPIC_VERTEX_PROJECT_ID") && e.has("CLOUD_ML_REGION")
	}
	return false
}

// Selection is the backends a review may use, in order.
type Selection struct {
	Backends []Backend
	// Explicit is true when DEAR_AGENT_REVIEW_BACKEND named the backends.
	// Only an explicit list may move to the next backend when one turns
	// its credentials down, because each backend bills differently and the
	// user chose that order. A backend the user named that then refuses
	// its credentials is a configured reviewer failing, not a missing login.
	Explicit bool
}

// Resolve picks the backends to try. Automatic resolution picks exactly one,
// so a review never moves from one billing path to another on its own:
//
//   - CLAUDE_CODE_USE_VERTEX=1 means the user put Claude Code on Vertex AI,
//     so Vertex is the one backend, and incomplete Vertex settings or a
//     missing CLI are a configuration error rather than a quiet switch to
//     the subscription;
//   - otherwise the subscription login, when the claude CLI is on PATH;
//   - otherwise the Anthropic API, when ANTHROPIC_API_KEY is set.
//
// An empty selection with a nil error means no credentials are configured
// (or reviews were turned off with "none"). An error means the configuration
// itself is wrong, such as an unknown backend name or a named backend that
// cannot run.
func Resolve(env Env) (Selection, error) {
	choice := strings.TrimSpace(strings.ToLower(env.Getenv(BackendEnv)))
	switch choice {
	case "", "auto":
		if env.Getenv(vertexSwitchEnv) == "1" {
			if !env.available(BackendVertex) {
				return Selection{}, fmt.Errorf("%s=1 asks for Vertex AI, but it cannot run here: %s", vertexSwitchEnv, missing(BackendVertex))
			}
			return Selection{Backends: []Backend{BackendVertex}}, nil
		}
		for _, b := range []Backend{BackendOAuth, BackendAPI} {
			if env.available(b) {
				return Selection{Backends: []Backend{b}}, nil
			}
		}
		return Selection{}, nil
	case "none":
		return Selection{Explicit: true}, nil
	}
	sel := Selection{Explicit: true}
	for name := range strings.SplitSeq(choice, ",") {
		b := Backend(strings.TrimSpace(name))
		switch b {
		case BackendOAuth, BackendAPI, BackendVertex:
		default:
			return Selection{}, fmt.Errorf("%s names unknown backend %q (want auto, none, oauth, api or vertex)", BackendEnv, name)
		}
		if slices.Contains(sel.Backends, b) {
			return Selection{}, fmt.Errorf("%s names %s twice", BackendEnv, b)
		}
		if !env.available(b) {
			return Selection{}, fmt.Errorf("%s names %s, but it cannot run here: %s", BackendEnv, b, missing(b))
		}
		sel.Backends = append(sel.Backends, b)
	}
	return sel, nil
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
