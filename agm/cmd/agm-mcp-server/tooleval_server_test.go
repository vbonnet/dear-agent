package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/xeipuuv/gojsonschema"
)

const (
	// toolEvalCaseEnv makes the test binary serve that case file over stdio.
	toolEvalCaseEnv = "AGM_TOOL_EVAL_CASE"
	// toolEvalRecordEnv is the JSON Lines file the server writes calls to.
	toolEvalRecordEnv = "AGM_TOOL_EVAL_RECORD"
	// toolEvalFakeModelEnv makes the test binary act as the claude CLI, playing
	// the case's "good" or "bad" example.
	toolEvalFakeModelEnv = "AGM_TOOL_EVAL_FAKE_MODEL"
)

// toolEvalMaxCalls ends a sample that loops. It backs up the CLI's turn cap.
const toolEvalMaxCalls = 15

// The test binary stands in for the two programs an eval starts: the MCP server
// the model talks to, and, in the self-test, the model's CLI. The server check
// comes first because the fake CLI's environment reaches it.
//
// This is an init and not a TestMain because a package can have only one
// TestMain, and a stand-in must act before the test flags are parsed: it is
// started with the CLI's arguments, not with go test's.
func init() {
	var err error
	switch {
	case os.Getenv(toolEvalCaseEnv) != "":
		err = serveToolEvalCase(os.Getenv(toolEvalCaseEnv), os.Getenv(toolEvalRecordEnv))
	case os.Getenv(toolEvalFakeModelEnv) != "":
		err = runFakeClaude(os.Args[1:], os.Getenv(toolEvalFakeModelEnv), os.Stdout)
	default:
		return
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "tool eval:", err)
		os.Exit(1)
	}
	os.Exit(0)
}

// toolEvalRecord is one line of the server's record.
type toolEvalRecord struct {
	// Listed marks that the model was given the live tools. A sample without
	// it says nothing about them.
	Listed bool          `json:"listed,omitempty"`
	Call   *toolEvalCall `json:"call,omitempty"`
}

func serveToolEvalCase(casePath, recordPath string) error {
	c, err := loadToolEvalCase(casePath)
	if err != nil {
		return err
	}
	record, err := os.OpenFile(recordPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer record.Close()
	server, err := newToolEvalServer(c, record)
	if err != nil {
		return err
	}
	if err := server.Run(context.Background(), &mcp.StdioTransport{}); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

// newToolEvalServer registers the production tools, then answers every call
// from the case before a production handler can run. Models see the live names,
// descriptions and schemas; AGM storage and tmux are never opened.
func newToolEvalServer(c toolEvalCase, record io.Writer) (*mcp.Server, error) {
	server := newMCPServer()
	registerMCPTools(server, &Config{})
	schemas := make(map[string]*gojsonschema.Schema)
	encoder := json.NewEncoder(record)
	calls := 0
	var mu sync.Mutex // a model may call several tools at once
	server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			mu.Lock()
			defer mu.Unlock()
			switch method {
			case "tools/list":
				result, err := next(ctx, method, req)
				if err != nil {
					return nil, err
				}
				if err := compileToolEvalSchemas(schemas, result); err != nil {
					return nil, err
				}
				return result, encoder.Encode(toolEvalRecord{Listed: true})
			case "tools/call":
				params, ok := req.GetParams().(*mcp.CallToolParamsRaw)
				if !ok {
					return nil, fmt.Errorf("tools/call params = %T", req.GetParams())
				}
				calls++
				call, answer := answerToolEvalCall(c, schemas, params)
				if err := encoder.Encode(toolEvalRecord{Call: &call}); err != nil {
					return nil, err
				}
				if calls > toolEvalMaxCalls {
					return toolEvalText("Too many tool calls in this conversation. Finish with what you have.", true), nil
				}
				return answer, nil
			default:
				return next(ctx, method, req)
			}
		}
	})
	return server, nil
}

func compileToolEvalSchemas(schemas map[string]*gojsonschema.Schema, result mcp.Result) error {
	list, ok := result.(*mcp.ListToolsResult)
	if !ok {
		return fmt.Errorf("tools/list result = %T", result)
	}
	for _, tool := range list.Tools {
		data, err := json.Marshal(tool.InputSchema)
		if err != nil {
			return err
		}
		schema, err := gojsonschema.NewSchema(gojsonschema.NewBytesLoader(data))
		if err != nil {
			return fmt.Errorf("compile %s schema: %w", tool.Name, err)
		}
		schemas[tool.Name] = schema
	}
	return nil
}

func answerToolEvalCall(c toolEvalCase, schemas map[string]*gojsonschema.Schema, params *mcp.CallToolParamsRaw) (toolEvalCall, *mcp.CallToolResult) {
	call := toolEvalCall{Tool: params.Name}
	raw := params.Arguments
	if len(raw) == 0 {
		raw = json.RawMessage(`{}`)
	}
	if err := json.Unmarshal(raw, &call.Args); err != nil {
		call.Rejected = err.Error()
	} else if schema := schemas[params.Name]; schema == nil {
		call.Rejected = "unknown tool"
	} else if verdict, err := schema.Validate(gojsonschema.NewBytesLoader(raw)); err != nil {
		call.Rejected = err.Error()
	} else if !verdict.Valid() {
		reasons := make([]string, 0, len(verdict.Errors()))
		for _, reason := range verdict.Errors() {
			reasons = append(reasons, reason.String())
		}
		call.Rejected = strings.Join(reasons, "; ")
	}
	if call.Rejected != "" {
		return call, toolEvalText("invalid arguments: "+call.Rejected, true)
	}
	for _, canned := range c.Results {
		if canned.Tool == call.Tool && canned.When.matches(call.Args) {
			return call, toolEvalText(expandToolEvalTimes(string(canned.Result), time.Now()), canned.Error)
		}
	}
	// Reads as an ordinary outage so the model is not told it is in a test.
	return call, toolEvalText(`{"status":503,"title":"Session store unavailable","detail":"The request was well-formed; this is a transient backend condition."}`, true)
}

func toolEvalText(text string, isError bool) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}, IsError: isError}
}

var toolEvalAgo = regexp.MustCompile(`\{\{ago ([0-9a-z]+)\}\}`)

// expandToolEvalTimes turns {{ago 3m}} into a timestamp, so that "running for
// three minutes" stays true whenever the case runs.
func expandToolEvalTimes(text string, now time.Time) string {
	return toolEvalAgo.ReplaceAllStringFunc(text, func(match string) string {
		ago, err := time.ParseDuration(toolEvalAgo.FindStringSubmatch(match)[1])
		if err != nil {
			return match
		}
		return now.Add(-ago).UTC().Format(time.RFC3339)
	})
}

func readToolEvalRecord(path string) (listed bool, calls []toolEvalCall, err error) {
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil, nil
	}
	if err != nil {
		return false, nil, err
	}
	defer file.Close()
	decoder := json.NewDecoder(file)
	for {
		var line toolEvalRecord
		if err := decoder.Decode(&line); errors.Is(err, io.EOF) {
			return listed, calls, nil
		} else if err != nil {
			return false, nil, fmt.Errorf("read %s: %w", path, err)
		}
		listed = listed || line.Listed
		if line.Call != nil {
			calls = append(calls, *line.Call)
		}
	}
}

// runFakeClaude is a scripted claude CLI. It reads the same flags, starts the
// configured MCP server as a real client, and plays one of the case's examples.
func runFakeClaude(args []string, example string, stdout io.Writer) error {
	value := func(flag string) string {
		if i := slices.Index(args, flag); i >= 0 && i+1 < len(args) {
			return args[i+1]
		}
		return ""
	}
	if !slices.Contains(args, "-p") || !slices.Contains(args, "--strict-mcp-config") || value("--allowedTools") != "mcp__agm" {
		return fmt.Errorf("unexpected flags: %q", args)
	}
	if i := slices.Index(args, "--tools"); i < 0 || i+1 >= len(args) || args[i+1] != "" {
		return fmt.Errorf("built-in tools are not disabled: %q", args)
	}
	for _, name := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL"} {
		if os.Getenv(name) != "" {
			return fmt.Errorf("%s reached the CLI", name)
		}
	}
	data, err := os.ReadFile(value("--mcp-config"))
	if err != nil {
		return err
	}
	var config claudeMCPConfig
	if err := json.Unmarshal(data, &config); err != nil {
		return err
	}
	agm := config.Servers["agm"]
	c, err := loadToolEvalCase(agm.Env[toolEvalCaseEnv])
	if err != nil {
		return err
	}
	calls := c.Examples.Good
	if example == "bad" {
		calls = c.Examples.Bad
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, agm.Command, agm.Args...)
	command.Env = os.Environ()
	for key, value := range agm.Env {
		command.Env = append(command.Env, key+"="+value)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "fake-claude", Version: "test"}, nil)
	session, err := client.Connect(ctx, &mcp.CommandTransport{Command: command}, nil)
	if err != nil {
		return err
	}
	defer session.Close()
	if _, err := session.ListTools(ctx, nil); err != nil {
		return err
	}
	for _, call := range calls {
		if _, err := session.CallTool(ctx, &mcp.CallToolParams{Name: call.Tool, Arguments: call.Args}); err != nil {
			return err
		}
	}
	return json.NewEncoder(stdout).Encode(claudeResult{Result: "played the " + example + " example", TurnCount: len(calls) + 1})
}

func TestToolEvalServerOffersLiveToolsAndNeverRunsThem(t *testing.T) {
	c := toolEvalCase{Results: []toolEvalResult{
		{Tool: "agm_list_sessions", When: toolEvalCondition{"filters.status": {"all"}}, Result: json.RawMessage(`{"n":2}`)},
		{Tool: "agm_list_sessions", Result: json.RawMessage(`{"at":"{{ago 1h}}"}`)},
	}}
	recordPath := filepath.Join(t.TempDir(), "calls.jsonl")
	record, err := os.Create(recordPath)
	if err != nil {
		t.Fatal(err)
	}
	defer record.Close()
	server, err := newToolEvalServer(c, record)
	if err != nil {
		t.Fatal(err)
	}
	serverSide, clientSide := mcp.NewInMemoryTransports()
	serverSession, err := server.Connect(t.Context(), serverSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = serverSession.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "test"}, nil)
	session, err := client.Connect(t.Context(), clientSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })

	offered, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	live, err := json.Marshal(registeredMCPTools(t, registerMCPTools))
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(offered.Tools)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(live) {
		t.Fatalf("offered tools differ from the live registration\n got %s\nwant %s", got, live)
	}

	call := func(name string, args map[string]any) (string, bool) {
		t.Helper()
		result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		return result.Content[0].(*mcp.TextContent).Text, result.IsError
	}
	if text, isError := call("agm_list_sessions", map[string]any{"filters": map[string]any{"status": "all"}}); text != `{"n":2}` || isError {
		t.Errorf("matched result = %q, error %v", text, isError)
	}
	if text, isError := call("agm_list_sessions", map[string]any{"filters": map[string]any{}}); isError || strings.Contains(text, "ago") {
		t.Errorf("fallback result = %q, error %v", text, isError)
	}
	// A production handler would open the session store; this one must not.
	if text, isError := call("agm_kill_session", map[string]any{"identifier": "x"}); !isError || !strings.Contains(text, "503") {
		t.Errorf("uncanned result = %q, error %v", text, isError)
	}
	if text, isError := call("agm_kill_session", map[string]any{"name": "x"}); !isError || !strings.Contains(text, "invalid arguments") {
		t.Errorf("schema violation = %q, error %v", text, isError)
	}

	listed, calls, err := readToolEvalRecord(recordPath)
	if err != nil {
		t.Fatal(err)
	}
	if !listed || len(calls) != 4 || calls[3].Rejected == "" || calls[2].Rejected != "" {
		t.Errorf("record = listed %v, calls %+v", listed, calls)
	}

	var parallel sync.WaitGroup
	for range toolEvalMaxCalls {
		parallel.Go(func() {
			_, _ = session.CallTool(t.Context(), &mcp.CallToolParams{Name: "agm_list_ops"})
		})
	}
	parallel.Wait()
	if text, _ := call("agm_list_ops", nil); !strings.Contains(text, "Too many tool calls") {
		t.Errorf("a looping model gets %q", text)
	}
	if _, calls, err := readToolEvalRecord(recordPath); err != nil || len(calls) != 5+toolEvalMaxCalls {
		t.Errorf("recorded %d calls, %v; want %d", len(calls), err, 5+toolEvalMaxCalls)
	}
}
