package stophook

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

func writeTranscript(t *testing.T, lines ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func summarize(t *testing.T, path string) (failed map[string]bool, texts []string) {
	t.Helper()
	failed = map[string]bool{}
	err := ReadTranscript(path, func(event Event) {
		if event.ToolCall == "" {
			texts = append(texts, event.Text)
			return
		}
		failed[event.ToolCall] = failed[event.ToolCall] || event.Failed
	})
	if err != nil {
		t.Fatal(err)
	}
	return failed, texts
}

func TestTranscriptRecordBoundary(t *testing.T) {
	const records = "first\nlast"
	for _, tc := range []struct {
		name    string
		wantErr error
		want    []string
	}{
		{"ordinary EOF", nil, []string{"first\n", "last"}},
		{"interrupted read", io.ErrUnexpectedEOF, []string{"first\n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var texts []string
			var src io.Reader = strings.NewReader(records)
			if tc.wantErr != nil {
				src = io.MultiReader(src, iotest.ErrReader(tc.wantErr))
			}
			err := scanTranscript(src, func(line []byte) bool {
				texts = append(texts, string(line))
				return true
			})
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("read error %v, want %v", err, tc.wantErr)
			}
			if !slices.Equal(texts, tc.want) {
				t.Errorf("visited %q, want %q", texts, tc.want)
			}
		})
	}
}

func TestReadTranscript(t *testing.T) {
	tests := []struct {
		name   string
		lines  []string
		failed map[string]bool
		text   string
	}{
		{
			name: "Claude Code with a null payload",
			lines: []string{
				`{"type":"user","payload":null,"message":{"content":[{"type":"tool_result","tool_use_id":"failed","is_error":true}]}}`,
				`{"type":"assistant","payload":null,"message":{"content":"Done."}}`,
			},
			failed: map[string]bool{"failed": true},
			text:   "Done.",
		},
		{
			name: "Claude Code",
			lines: []string{
				`{"type":"user","message":{"role":"user","content":"please fix it"}}`,
				`{"type":"assistant","message":{"content":[{"type":"text","text":"Looking."},{"type":"tool_use","id":"a"}]}}`,
				`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"a","content":"no such file","is_error":true}]}}`,
				`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"b","content":[{"type":"text","text":"ok"}]}]}}`,
				`{"type":"system","content":["not","text"],"message":"not an object"}`,
				`{"type":"assistant","message":{"content":"Done."}}`,
			},
			failed: map[string]bool{"a": true, "b": false},
			text:   "Looking.|Done.",
		},
		{
			name: "Codex",
			lines: []string{
				`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"go"}]}}`,
				`{"type":"response_item","payload":{"type":"function_call_output","call_id":"a","output":"Chunk ID: 11f838\nWall time: 0.0003 seconds\nProcess exited with code 2\nOriginal token count: 14\nOutput:\nls: no such file\n"}}`,
				`{"type":"response_item","payload":{"type":"function_call_output","call_id":"b","output":"Chunk ID: 74b64a\nWall time: 0.0 seconds\nProcess exited with code 0\nOutput:\nProcess exited with code 1\n"}}`,
				`{"type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"c","output":"Exit code: 1\nWall time: 0 seconds\nOutput:\n"}}`,
				`{"type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"d","output":"apply_patch verification failed: Failed to read file"}}`,
				`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"McpToolCall","id":"e","status":"failed"}}}`,
				`{"type":"response_item","payload":{"type":"function_call_output","call_id":"e","output":"the server said no"}}`,
				`{"type":"response_item","payload":{"type":"function_call_output","call_id":"f","output":[{"type":"input_image"}]}}`,
				`{"type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"g","output":"Exit code: 0\nWall time: 0 seconds\nOutput:\nProcess exited with code 1\n"}}`,
				`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Done."}]}}`,
			},
			failed: map[string]bool{"a": true, "b": false, "c": true, "d": true, "e": true, "f": false, "g": false},
			text:   "Done.",
		},
		{
			name: "Antigravity",
			lines: []string{
				`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","content":"go"}`,
				`{"step_index":1,"source":"MODEL","type":"RUN_COMMAND","status":"DONE","content":"Created At: 2026-12-01T10:00:00Z\nCompleted At: 2026-12-01T10:00:01Z\n\n\t\t\t\tThe command failed with exit code: 127\n\t\t\t\tOutput:\n"}`,
				`{"step_index":2,"source":"MODEL","type":"RUN_COMMAND","status":"DONE","content":"The command completed successfully."}`,
				`{"step_index":7,"source":"MODEL","type":"RUN_COMMAND","status":"DONE","content":"Created At: 2026-12-01T10:00:00Z\n\t\t\t\tThe command completed successfully.\n\t\t\t\tOutput:\n\t\t\t\tThe command failed with exit code: 1\n"}`,
				`{"step_index":3,"source":"MODEL","type":"CODE_ACTION","status":"ERROR","content":"no match"}`,
				`{"step_index":4,"source":"SYSTEM","type":"EPHEMERAL_MESSAGE","status":"DONE","content":"noise"}`,
				`{"step_index":5,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","tool_calls":[]}`,
				`{"step_index":6,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":"Done."}`,
				`{"step_index":8,"source":"MODEL","type":"RUN_COMMAND","status":"RUNNING"}`,
				`{"step_index":9,"source":"MODEL","status":"DONE"}`,
				`{"step_index":10,"source":"MODEL","type":"VIEW_FILE"}`,
			},
			failed: map[string]bool{"1": true, "2": false, "3": true, "7": false},
			text:   "Done.",
		},
		{
			name: "results without an ID and empty text are skipped",
			lines: []string{
				`{"type":"user","message":{"content":[{"type":"tool_result","is_error":true}]}}`,
				`{"type":"assistant","message":{"content":[{"type":"text","text":""},{"type":"thinking","thinking":"hm"}]}}`,
				`{"type":"response_item","payload":{"type":"function_call_output","output":"Exit code: 1\n"}}`,
				`{"type":"event_msg","payload":{"type":"item_completed","item":{"status":"failed"}}}`,
				`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_image"},{"type":"output_text","text":"Done."}]}}`,
			},
			failed: map[string]bool{},
			text:   "Done.",
		},
		{
			name:   "broken lines are skipped",
			lines:  []string{`{"type":"user","mess`, ``, `[]`, `{"type":"assistant","message":{"content":"Done."}}`},
			failed: map[string]bool{},
			text:   "Done.",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			failed, texts := summarize(t, writeTranscript(t, tt.lines...))
			if got := strings.Join(texts, "|"); got != tt.text {
				t.Errorf("text = %q, want %q", got, tt.text)
			}
			if len(failed) != len(tt.failed) {
				t.Errorf("tool calls = %v, want %v", failed, tt.failed)
			}
			for call, want := range tt.failed {
				if got, seen := failed[call]; !seen || got != want {
					t.Errorf("call %q: failed = %v (seen %v), want %v", call, got, seen, want)
				}
			}
		})
	}
}

func TestReadTranscript_NoFile(t *testing.T) {
	if err := ReadTranscript(filepath.Join(t.TempDir(), "gone.jsonl"), func(Event) {}); err == nil {
		t.Fatal("expected an error for a missing transcript")
	}
}

func TestReadTranscript_HomePath(t *testing.T) {
	path := writeTranscript(t, `{"type":"assistant","message":{"content":"Done."}}`)
	t.Setenv("HOME", filepath.Dir(path))
	if _, texts := summarize(t, "~/session.jsonl"); len(texts) != 1 {
		t.Fatalf("texts = %v, want one", texts)
	}
}

func TestCodexExec(t *testing.T) {
	const (
		cli       = `{"type":"session_meta","payload":{"source":"cli"}}`
		exec      = `{"type":"session_meta","payload":{"source":"exec"}}`
		byPerson  = `{"type":"event_msg","payload":{"type":"task_started","turn_attribution":{"turn_trigger":"user"}}}`
		byProgram = `{"type":"event_msg","payload":{"type":"task_started","turn_attribution":{"turn_trigger":"exec"}}}`
		quoted    = `{"type":"response_item","payload":{"type":"function_call_output","output":"{\"turn_trigger\":\"exec\"}"}}`
	)
	tests := []struct {
		name   string
		record []string
		want   bool
	}{
		{"exec, older record", []string{exec}, true},
		{"terminal, older record", []string{cli}, false},
		{"exec", []string{exec, byProgram}, true},
		{"terminal", []string{cli, byPerson, quoted}, false},
		{"a script resumes a person's session", []string{cli, byPerson, byProgram}, true},
		{"a person resumes a script's session", []string{exec, byProgram, byPerson}, false},
		{"no source", []string{`{"type":"session_meta","payload":{}}`, byProgram}, true},
		{"subagent", []string{`{"type":"session_meta","payload":{"source":{"subagent":"review"}}}`}, false},
		{"Claude Code", []string{`{"type":"user","message":{"content":"hi"}}`, byProgram}, false},
		{"broken", []string{`not json`, byProgram}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := CodexExec(writeTranscript(t, strings.Join(tt.record, "\n"))); got != tt.want {
				t.Errorf("CodexExec = %v, want %v", got, tt.want)
			}
		})
	}
	if CodexExec(filepath.Join(t.TempDir(), "gone.jsonl")) {
		t.Error("a missing record is no codex exec run")
	}
}

func TestClaudeSDK(t *testing.T) {
	for entrypoint, want := range map[string]bool{"sdk-cli": true, "sdk-ts": true, "cli": false} {
		record := `{"type":"queue-operation"}` + "\nnot json\n" + `{"type":"user","entrypoint":"` + entrypoint + `"}`
		if got := ClaudeSDK(writeTranscript(t, record)); got != want {
			t.Errorf("ClaudeSDK with %q = %v, want %v", entrypoint, got, want)
		}
	}
	const person, program = `{"type":"user","entrypoint":"cli"}`, `{"type":"user","entrypoint":"sdk-cli"}`
	if !ClaudeSDK(writeTranscript(t, person, program, `{"type":"summary"}`)) {
		t.Error("a script that resumes a person's session reads the answer")
	}
	if ClaudeSDK(writeTranscript(t, program, person)) {
		t.Error("a person who resumes a script's session reads the answer")
	}
	if ClaudeSDK(writeTranscript(t, `{"type":"session_meta"}`)) {
		t.Error("a record without an entry point is no SDK run")
	}
}

func TestReadTranscript_Time(t *testing.T) {
	want := time.Date(2026, 12, 30, 6, 52, 7, 0, time.UTC)
	for name, line := range map[string]string{
		"Claude Code": `{"type":"assistant","timestamp":"2026-12-30T06:52:07Z","message":{"content":"Done."}}`,
		"Codex":       `{"timestamp":"2026-12-30T06:52:07.000Z","payload":{"type":"message","role":"assistant","content":[{"text":"Done."}]}}`,
		"Antigravity": `{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","created_at":"2026-12-30T06:52:07Z","content":"Done."}`,
		"both names":  `{"type":"assistant","timestamp":"2026-12-30T06:52:07Z","created_at":"2026-12-29T00:00:00Z","message":{"content":"Done."}}`,
	} {
		seen := 0
		if err := ReadTranscript(writeTranscript(t, line), func(event Event) {
			seen++
			if !event.Time.Equal(want) {
				t.Errorf("%s: time = %v, want %v", name, event.Time, want)
			}
		}); err != nil || seen != 1 {
			t.Errorf("%s: %d events and error %v, want one event", name, seen, err)
		}
	}
	for _, stamp := range []string{`"soon"`, `17`, `null`} {
		line := `{"type":"assistant","timestamp":` + stamp + `,"message":{"content":"Done."}}`
		if err := ReadTranscript(writeTranscript(t, line), func(event Event) {
			if !event.Time.IsZero() || event.Text != "Done." {
				t.Errorf("time stamp %s gave %+v, want the text with no time", stamp, event)
			}
		}); err != nil {
			t.Error(err)
		}
	}
}

func TestReadTranscript_Message(t *testing.T) {
	for name, lines := range map[string][]string{
		"Claude Code": {
			`{"type":"assistant","message":{"id":"m1","content":[{"type":"text","text":"One"}]}}`,
			`{"type":"assistant","message":{"id":"m1","content":[{"type":"text","text":"message."}]}}`,
			`{"type":"assistant","message":{"id":"m2","content":[{"type":"text","text":"Another."}]}}`,
		},
		"Codex": {
			`{"payload":{"type":"message","role":"assistant","content":[{"text":"One"},{"text":"message."}]}}`,
			`{"payload":{"type":"message","role":"assistant","content":[{"text":"Another."}]}}`,
		},
	} {
		var ids []string
		if err := ReadTranscript(writeTranscript(t, lines...), func(event Event) {
			ids = append(ids, event.Message)
		}); err != nil {
			t.Fatal(err)
		}
		if len(ids) != 3 || ids[0] == "" || ids[0] != ids[1] || ids[1] == ids[2] {
			t.Errorf("%s: messages %q, want the first two parts in one message and the third in another", name, ids)
		}
	}
}

func TestCodexSubagent(t *testing.T) {
	for source, want := range map[string]bool{
		`{"subagent":"review"}`:                     true,
		`{"subagent":{"thread_spawn":{"depth":1}}}`: true,
		`{"custom":"editor"}`:                       false,
		`"cli"`:                                     false,
		`null`:                                      false,
		`{"subagent":null}`:                         false,
	} {
		record := `{"type":"session_meta","payload":{"source":` + source + `}}`
		if got := CodexSubagent(writeTranscript(t, record)); got != want {
			t.Errorf("CodexSubagent with source %s = %v, want %v", source, got, want)
		}
	}
	if CodexSubagent(filepath.Join(t.TempDir(), "gone.jsonl")) {
		t.Error("a missing record is no subagent's")
	}
}
