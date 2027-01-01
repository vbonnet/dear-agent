package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These tests put the gateway on a live MCP server and call it through a live
// client. A middleware that reads a hand-built request can pass its own tests
// and still never recognize what the server sends it.

// serveTools installs a gateway built from cfg on a server offering tools, and
// returns a connected client with a count of how often each tool ran.
func serveTools(t *testing.T, cfg *Config, logger *slog.Logger, tools ...string) (*mcp.ClientSession, map[string]int) {
	t.Helper()
	ctx := context.Background()
	ran := make(map[string]int)

	server := mcp.NewServer(&mcp.Implementation{Name: "gateway-test", Version: "1"}, nil)
	for _, name := range tools {
		mcp.AddTool(server, &mcp.Tool{Name: name},
			func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
				ran[name]++
				return &mcp.CallToolResult{}, nil, nil
			})
	}
	New(cfg, logger).Install(server)

	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Connect(ctx, serverTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = serverSession.Close() })

	client := mcp.NewClient(&mcp.Implementation{Name: "gateway-test-client", Version: "1"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })

	return session, ran
}

func callTool(session *mcp.ClientSession, name string) error {
	_, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: map[string]any{}})
	return err
}

func TestServer_RejectsUnnamedCallUnderEveryPolicy(t *testing.T) {
	for _, policy := range []ScopePolicy{PolicyAllow, PolicyDeny} {
		t.Run(string(policy), func(t *testing.T) {
			cfg := DefaultConfig()
			cfg.DefaultPolicy = policy
			cfg.Allowlist = []string{"list_things"}
			session, ran := serveTools(t, cfg, testLogger, "list_things")

			require.ErrorContains(t, callTool(session, ""), "without a readable tool name")
			require.Empty(t, ran)
			require.NoError(t, callTool(session, "list_things"))
			assert.Equal(t, map[string]int{"list_things": 1}, ran)
		})
	}
}

func TestServer_DenyPolicyRunsOnlyAllowlistedTools(t *testing.T) {
	cfg := DefaultConfig()
	cfg.DefaultPolicy = PolicyDeny
	cfg.Allowlist = []string{"list_things"}
	session, ran := serveTools(t, cfg, testLogger, "list_things", "kill_things")

	require.NoError(t, callTool(session, "list_things"))
	require.ErrorContains(t, callTool(session, "kill_things"), "not permitted")

	assert.Equal(t, map[string]int{"list_things": 1}, ran)
}

func TestServer_DenylistBlocksToolUnderAllowPolicy(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Denylist = []string{"kill_things"}
	session, ran := serveTools(t, cfg, testLogger, "list_things", "kill_things")

	require.NoError(t, callTool(session, "list_things"))
	require.ErrorContains(t, callTool(session, "kill_things"), "not permitted")

	assert.Equal(t, map[string]int{"list_things": 1}, ran)
}

func TestServer_RateLimitStopsOneToolWithoutBlockingAnother(t *testing.T) {
	cfg := DefaultConfig()
	cfg.RateLimits.ToolOverrides = map[string]int{"list_things": 2}
	session, ran := serveTools(t, cfg, testLogger, "list_things", "show_thing")

	require.NoError(t, callTool(session, "list_things"))
	require.NoError(t, callTool(session, "list_things"))
	require.ErrorContains(t, callTool(session, "list_things"), "rate limit exceeded")
	require.NoError(t, callTool(session, "show_thing"))

	assert.Equal(t, map[string]int{"list_things": 2, "show_thing": 1}, ran)
}

func TestServer_CircuitOpensAfterRepeatedCallFailures(t *testing.T) {
	cfg := DefaultConfig()
	cfg.CircuitBreaker.FailureThreshold = 2
	session, _ := serveTools(t, cfg, testLogger, "list_things")

	// The server answers a call to a tool it doesn't have with a protocol error.
	for range 2 {
		require.ErrorContains(t, callTool(session, "missing"), "unknown tool")
	}
	require.ErrorContains(t, callTool(session, "missing"), "circuit breaker open")
	require.NoError(t, callTool(session, "list_things"))
}

func TestServer_AuditNamesAllowedAndDeniedTools(t *testing.T) {
	var log bytes.Buffer
	// The session cleanup runs before inspecting the log. No handler
	// can append to it while the test reads the structured records.
	t.Run("calls", func(t *testing.T) {
		cfg := DefaultConfig()
		cfg.Denylist = []string{"kill_things"}
		session, _ := serveTools(t, cfg, slog.New(slog.NewJSONHandler(&log, nil)), "list_things", "kill_things")
		require.NoError(t, callTool(session, "list_things"))
		require.ErrorContains(t, callTool(session, "kill_things"), "not permitted")
	})

	type outcome struct{ Tool, Status string }
	var got []outcome
	for line := range bytes.SplitSeq(bytes.TrimSpace(log.Bytes()), []byte("\n")) {
		var entry struct{ Msg, Method, Tool, Status string }
		require.NoError(t, json.Unmarshal(line, &entry))
		if entry.Msg == "gateway.audit" && entry.Method == "tools/call" {
			got = append(got, outcome{entry.Tool, entry.Status})
		}
	}
	assert.ElementsMatch(t, []outcome{{"list_things", "ok"}, {"kill_things", "error"}}, got)
}
