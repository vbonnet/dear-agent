package stophook

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Event is one thing a session record shows: a tool call that came back, or
// text that the agent wrote.
type Event struct {
	// ToolCall identifies the call. It is empty for text. A record can mention
	// one call twice, so count distinct values.
	ToolCall string
	// Failed says that the harness marked the call as failed.
	Failed bool
	// Text is what the agent wrote.
	Text string
	// Message is the same for the parts of one message, and for no other.
	Message string
	// Time is when the record says it happened, or zero where it doesn't say.
	Time time.Time
}

// ReadTranscript calls visit for each event in a whole session record, in
// order. It reads the records of Claude Code, Codex and Antigravity, and skips
// lines that it does not know.
func ReadTranscript(path string, visit func(Event)) error {
	number := 0
	return readLines(path, func(line []byte) bool {
		number++
		events := parseLine(line)
		if len(events) == 0 {
			return true
		}
		at := lineTime(line)
		for _, event := range events {
			event.Time = at
			if event.Message == "" {
				event.Message = "line " + strconv.Itoa(number)
			}
			visit(event)
		}
		return true
	})
}

// CodexExec says whether a program started the last turn of a Codex session to
// read its answer, as "codex exec" does. Newer records name what started each
// turn, because a script can resume a session that a person began. Older ones
// only say on the first line how the session began.
func CodexExec(path string) bool {
	first, started := true, ""
	err := readLines(path, func(line []byte) bool {
		if !first && !bytes.Contains(line, []byte(`"turn_trigger"`)) {
			return true // spares parsing the long lines
		}
		var entry struct {
			Type    string `json:"type"`
			Payload struct {
				Type   string          `json:"type"`
				Source json.RawMessage `json:"source"` // an object for subagents
				Turn   struct {
					Trigger string `json:"turn_trigger"`
				} `json:"turn_attribution"`
			} `json:"payload"`
		}
		if json.Unmarshal(line, &entry) != nil {
			return !first
		}
		switch {
		case first && entry.Type != "session_meta":
			return false // not a Codex record
		case first:
			first = false
			started = strings.Trim(string(entry.Payload.Source), `"`)
		case entry.Payload.Type == "task_started" && entry.Payload.Turn.Trigger != "":
			started = entry.Payload.Turn.Trigger
		}
		return true
	})
	return err == nil && started == "exec"
}

// CodexSubagent says whether another session started this Codex session. Codex
// keeps the records of both in one place.
func CodexSubagent(path string) bool {
	subagent := false
	err := readLines(path, func(line []byte) bool {
		var entry struct {
			Payload struct {
				Source struct { // a plain string for other sessions
					Subagent any `json:"subagent"`
				} `json:"source"`
			} `json:"payload"`
		}
		subagent = json.Unmarshal(line, &entry) == nil && entry.Payload.Source.Subagent != nil
		return false // only the first line says it
	})
	return err == nil && subagent
}

// ClaudeSDK says whether a program last started a Claude Code session to read
// its answer, as "claude -p" and the SDKs do. The record names the entry point
// on most lines, and the last one counts, because a script can resume a session
// that a person began. Sessions under Remote Control can look the same.
func ClaudeSDK(path string) bool {
	entrypoint := ""
	err := readLines(path, func(line []byte) bool {
		var entry struct {
			Entrypoint string `json:"entrypoint"`
		}
		if json.Unmarshal(line, &entry) == nil && entry.Entrypoint != "" {
			entrypoint = entry.Entrypoint
		}
		return true
	})
	return err == nil && strings.HasPrefix(entrypoint, "sdk-")
}

// readLines calls visit for each line of a session record until it returns
// false.
func readLines(path string, visit func([]byte) bool) error {
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		home, err := os.UserHomeDir()
		if err != nil {
			return fmt.Errorf("finding the home folder: %w", err)
		}
		path = filepath.Join(home, rest)
	}
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("opening the transcript: %w", err)
	}
	defer file.Close()
	return scanTranscript(file, visit)
}

func scanTranscript(src io.Reader, visit func([]byte) bool) error {
	// One tool result can be megabytes long, so no line length is assumed.
	reader := bufio.NewReader(src)
	for {
		line, err := reader.ReadBytes('\n')
		// Only a clean EOF can finish a record without a newline.
		eof := errors.Is(err, io.EOF)
		if err != nil && !eof {
			return fmt.Errorf("reading the transcript: %w", err)
		}
		if len(line) == 0 || !visit(line) || eof {
			return nil
		}
	}
}

type transcriptLine struct {
	Type string `json:"type"`

	// Claude Code.
	Message struct {
		ID      string          `json:"id"` // a message can take several lines
		Content json.RawMessage `json:"content"`
	} `json:"message"`

	// Codex.
	Payload *json.RawMessage `json:"payload"`

	// Antigravity.
	StepIndex *int   `json:"step_index"`
	Source    string `json:"source"`
	Status    string `json:"status"`
	Content   string `json:"content"`
}

func parseLine(line []byte) []Event {
	var entry transcriptLine
	// Other kinds of line can use the same names for other types. Unmarshal
	// fills in the rest, so only broken JSON is skipped here.
	var otherType *json.UnmarshalTypeError
	if err := json.Unmarshal(line, &entry); err != nil && !errors.As(err, &otherType) {
		return nil
	}
	switch {
	case entry.StepIndex != nil:
		return antigravityEvents(entry)
	case entry.Payload != nil:
		return codexEvents(*entry.Payload)
	default:
		return claudeEvents(entry)
	}
}

// lineTime reads the time stamp of a line, in the form that each harness uses.
func lineTime(line []byte) time.Time {
	var stamp struct {
		Timestamp string `json:"timestamp"`  // Claude Code and Codex
		CreatedAt string `json:"created_at"` // Antigravity
	}
	if json.Unmarshal(line, &stamp) != nil {
		return time.Time{}
	}
	at, err := time.Parse(time.RFC3339, cmp.Or(stamp.Timestamp, stamp.CreatedAt))
	if err != nil {
		return time.Time{}
	}
	return at
}

func claudeEvents(entry transcriptLine) []Event {
	var text string
	if json.Unmarshal(entry.Message.Content, &text) == nil {
		if entry.Type == "assistant" && text != "" {
			return []Event{{Text: text, Message: entry.Message.ID}}
		}
		return nil
	}
	var blocks []struct {
		Type      string `json:"type"`
		Text      string `json:"text"`
		ToolUseID string `json:"tool_use_id"`
		IsError   bool   `json:"is_error"`
	}
	if json.Unmarshal(entry.Message.Content, &blocks) != nil {
		return nil
	}
	var events []Event
	for _, block := range blocks {
		switch {
		case block.Type == "tool_result" && block.ToolUseID != "":
			events = append(events, Event{ToolCall: block.ToolUseID, Failed: block.IsError})
		case block.Type == "text" && entry.Type == "assistant" && block.Text != "":
			events = append(events, Event{Text: block.Text, Message: entry.Message.ID})
		}
	}
	return events
}

// codexFailure matches what Codex writes at the top of the output of a call
// that failed. Codex has no error flag there. Only its own header lines can come
// before the exit code, so what a command printed is never taken for one.
var codexFailure = regexp.MustCompile(
	`\A(?:(?:(?:Command|Chunk ID|Wall time): [^\n]*\n)*(?:Process exited with code|Exit code:) -?[1-9]` +
		`|apply_patch verification failed|exec_command failed|unsupported call|unable to )`)

func codexEvents(raw json.RawMessage) []Event {
	var payload struct {
		Type    string          `json:"type"`
		Role    string          `json:"role"`
		CallID  string          `json:"call_id"`
		Output  json.RawMessage `json:"output"`
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
		Item struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		} `json:"item"`
	}
	if json.Unmarshal(raw, &payload) != nil {
		return nil
	}
	switch {
	case strings.HasSuffix(payload.Type, "_call_output") && payload.CallID != "":
		var output string
		if json.Unmarshal(payload.Output, &output) != nil {
			output = "" // pictures and other parts carry no exit code
		}
		return []Event{{ToolCall: payload.CallID, Failed: codexFailure.MatchString(output)}}
	case payload.Type == "item_completed" && payload.Item.Status == "failed" && payload.Item.ID != "":
		return []Event{{ToolCall: payload.Item.ID, Failed: true}}
	case payload.Type == "message" && payload.Role == "assistant":
		var events []Event
		for _, part := range payload.Content {
			if part.Text != "" {
				events = append(events, Event{Text: part.Text})
			}
		}
		return events
	default:
		return nil
	}
}

// antigravityFailure matches the line in which Antigravity says how a command
// ended. Only its own two time stamps come before it.
var antigravityFailure = regexp.MustCompile(
	`\A(?:(?:Created|Completed) At: [^\n]*\n)*\s*The command failed with exit code: -?[1-9]`)

func antigravityEvents(entry transcriptLine) []Event {
	switch {
	case entry.Type == "PLANNER_RESPONSE":
		if entry.Content == "" {
			return nil
		}
		return []Event{{Text: entry.Content}}
	case entry.Source != "MODEL" || entry.Type == "":
		return nil
	case entry.Status != "DONE" && entry.Status != "ERROR":
		return nil
	default:
		failed := entry.Status == "ERROR" ||
			(entry.Type == "RUN_COMMAND" && antigravityFailure.MatchString(entry.Content))
		return []Event{{ToolCall: strconv.Itoa(*entry.StepIndex), Failed: failed}}
	}
}
