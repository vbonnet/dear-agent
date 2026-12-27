package gateway

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ScopePolicy determines the default behavior for unlisted tools.
type ScopePolicy string

// ScopePolicy values for default tool access.
const (
	PolicyAllow ScopePolicy = "allow" // Allow unless explicitly denied
	PolicyDeny  ScopePolicy = "deny"  // Deny unless explicitly allowed
)

// ScopeEnforcer controls which tools are accessible based on allowlist/denylist config.
type ScopeEnforcer struct {
	policy    ScopePolicy
	allowlist map[string]bool
	denylist  map[string]bool
	logger    *slog.Logger
}

// NewScopeEnforcer creates a scope enforcer with the given policy and lists.
func NewScopeEnforcer(policy ScopePolicy, allowlist, denylist []string, logger *slog.Logger) *ScopeEnforcer {
	allow := make(map[string]bool, len(allowlist))
	for _, t := range allowlist {
		allow[t] = true
	}
	deny := make(map[string]bool, len(denylist))
	for _, t := range denylist {
		deny[t] = true
	}
	return &ScopeEnforcer{
		policy:    policy,
		allowlist: allow,
		denylist:  deny,
		logger:    logger,
	}
}

// Middleware returns an MCP middleware that enforces tool scope.
// Only applies to the tools/call method.
func (s *ScopeEnforcer) Middleware() mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			// Only enforce scope on tool calls
			if method != "tools/call" {
				return next(ctx, method, req)
			}

			// A call whose tool can't be read can't be checked against either
			// list, so it is refused whatever the policy says.
			toolName := extractToolName(req)
			if toolName == "" {
				s.logger.WarnContext(ctx, "gateway.scope: tool call without a readable name refused", "policy", s.policy)
				return nil, errors.New("tool call without a readable tool name is not permitted by gateway scope policy")
			}

			if !s.isAllowed(toolName) {
				s.logger.WarnContext(ctx, "gateway.scope: tool denied", "tool", toolName, "policy", s.policy)
				return nil, fmt.Errorf("tool %q is not permitted by gateway scope policy", toolName)
			}

			return next(ctx, method, req)
		}
	}
}

// isAllowed checks if a tool is permitted under the current policy.
func (s *ScopeEnforcer) isAllowed(tool string) bool {
	// Explicit deny always wins
	if s.denylist[tool] {
		return false
	}

	//nolint:exhaustive // intentional partial: handles the relevant subset
	switch s.policy {
	case PolicyDeny:
		// Must be explicitly allowed
		return s.allowlist[tool]
	default: // PolicyAllow
		// Allowed unless denied (already checked above)
		return true
	}
}

// extractToolName returns the tool a tools/call request names, or "" when the
// request carries no readable name.
//
// A server hands receiving middleware *mcp.CallToolParamsRaw, because it routes
// the call before it unmarshals the arguments. *mcp.CallToolParams is the
// client-side shape of the same request.
func extractToolName(req mcp.Request) string {
	switch p := req.GetParams().(type) {
	case *mcp.CallToolParamsRaw:
		if p != nil {
			return p.Name
		}
	case *mcp.CallToolParams:
		if p != nil {
			return p.Name
		}
	}
	return ""
}
