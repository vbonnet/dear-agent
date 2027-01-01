// stop-retrospect asks an agent that is about to finish to end with a short
// DEAR retro, and tells it how many of its steps really failed. It asks at most
// once per stop, and any problem of its own lets the agent stop.
//
// With -since it is no hook, and lists which recent sessions ended with a retro.
package main

import (
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vbonnet/dear-agent/pkg/stophook"
)

// minSteps is how much work makes a retro worth reading. Shorter turns are
// quick looks, and get asked only when a step failed. Steps add up until the
// next retro, so a session of short turns is asked too.
const minSteps = 5

func main() {
	var since time.Duration
	flag.Func("since", "don't act as a hook: list the sessions of this last while, such as 24h, and their retros",
		func(value string) (err error) {
			since, err = parseSince(value)
			return err
		})
	flag.Parse()
	if since > 0 {
		home, err := os.UserHomeDir()
		if err == nil {
			err = list(os.Stdout, home, time.Now().Add(-since))
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "[stop-retrospect] %v\n", err)
			os.Exit(1)
		}
		return
	}
	os.Exit(stophook.RunWithTimeout(10*time.Second, func() int {
		if err := run(os.Stdin, os.Stdout); err != nil {
			fmt.Fprintf(os.Stderr, "[stop-retrospect] %v\n", err)
		}
		return 0
	}))
}

func run(stdin io.Reader, stdout io.Writer) error {
	input, err := stophook.ReadInput(stdin)
	if err != nil {
		return err
	}
	path := input.TranscriptPath
	if path == "" {
		path = findConversationFile(input.SessionID)
	}
	if path == "" || !wanted(input) || oneShot(path) {
		return nil
	}
	work, err := readWork(path, input.LastMessage)
	if err != nil {
		return err
	}
	if ask := work.ask(); ask != "" {
		return stophook.KeepGoing(stdout, ask)
	}
	return nil
}

// wanted says whether this stop is one where a retro is asked for.
func wanted(input *stophook.Input) bool {
	switch {
	case os.Getenv("DEAR_RETRO") == "0":
		return false
	case input.Continued:
		return false // asked already
	case input.Event != "" && input.Event != "Stop":
		return false // a subagent reports to its parent, which writes the retro
	default:
		return true
	}
}

// oneShot says whether a program started this session to read its answer, such
// as "claude -p", an SDK or "codex exec". An added retro could break what that
// program parses, or end up where it posts the answer.
func oneShot(transcript string) bool {
	// Remote Control is interactive, but a codex exec child can inherit its environment.
	if strings.HasPrefix(os.Getenv("CLAUDE_CODE_ENTRYPOINT"), "sdk-") && os.Getenv("CLAUDE_CODE_BRIDGE_SESSION_ID") == "" {
		return true
	}
	return stophook.CodexExec(transcript)
}

// work is what a session did since its last retro, and how it is ending.
type work struct {
	steps  int
	failed int
	last   string
}

// readWork reads the session record. lastMessage is the final message when the
// harness sends it, because the record can be a moment behind.
func readWork(path, lastMessage string) (work, error) {
	steps := map[string]bool{} // failed, by tool call: a record can name one twice
	covered := steps           // what the newest retro was about
	last, lastID, retroID := "", "", ""

	err := stophook.ReadTranscript(path, func(event stophook.Event) {
		if event.ToolCall != "" {
			steps[event.ToolCall] = steps[event.ToolCall] || event.Failed
			last = "" // so far, this work ends without a message
			return
		}
		if event.Message != lastID {
			last, lastID = "", event.Message
		}
		last = strings.TrimSpace(last + "\n\n" + event.Text) // a message can come in parts
		if hasRetro(event.Text) && event.Message != retroID {
			covered, steps = steps, map[string]bool{}
			retroID = event.Message
		}
	})
	if err != nil {
		return work{}, err
	}
	// The record can hold the last message whole, or only its first parts so far.
	recorded, final := withoutSpace(last), withoutSpace(lastMessage)
	inRecord := strings.HasSuffix(recorded, final) || (hasRetro(last) && strings.HasPrefix(final, recorded))
	if lastMessage != "" {
		last = lastMessage
	}
	if hasRetro(last) && inRecord {
		steps = covered // this last retro closed them
	}

	result := count(steps)
	result.last = last
	return result, nil
}

// count adds up steps, which hold for each tool call whether it failed.
func count(steps map[string]bool) work {
	result := work{steps: len(steps)}
	for _, failed := range steps {
		if failed {
			result.failed++
		}
	}
	return result
}

// withoutSpace makes a message comparable, however its parts were joined.
func withoutSpace(message string) string { return strings.Join(strings.Fields(message), "") }

var (
	retroLine   = regexp.MustCompile(`(?im)^\W*(?:dear )?retro(?:spective)?(?:\W*:|\W*$|\W+\d)`)
	statedCount = regexp.MustCompile(`(?i)(\d+) of (?:the )?(\d+) steps? failed`)
)

// retroIn returns the retro in a message, from its heading on, or nothing.
func retroIn(message string) string {
	at := retroLine.FindStringIndex(message)
	if at == nil {
		return ""
	}
	return strings.TrimSpace(message[at[0]:])
}

func hasRetro(message string) bool { return retroIn(message) != "" }

// isReal says whether there is enough work to learn from.
func (w work) isReal() bool { return w.steps >= minSteps || w.failed > 0 }

// waits says whether the message ends by asking something, also when the
// choices or a short note follow the question. The agent then waits for a
// person, and being told to go on could push it past their answer.
func waits(message string) bool {
	left := 5
	for _, line := range slices.Backward(strings.Split(message, "\n")) {
		line = strings.TrimRight(line, " \t\r*_`)\"”")
		if line == "" {
			continue
		}
		if strings.HasSuffix(line, "?") || strings.HasSuffix(line, "？") {
			return true
		}
		if left--; left == 0 {
			break
		}
	}
	return false
}

// ask returns what to tell the agent, or nothing when it can stop.
func (w work) ask() string {
	if waits(w.last) {
		return ""
	}
	count := fmt.Sprintf("%d of %d steps failed", w.failed, w.steps)
	if retro := retroIn(w.last); retro != "" {
		stated := statedCount.FindStringSubmatch(retro)
		if w.failed == 0 || (stated != nil && stated[1] == strconv.Itoa(w.failed) && stated[2] == strconv.Itoa(w.steps)) {
			return ""
		}
		return fmt.Sprintf(recountRequest, count)
	}
	if !w.isReal() {
		return ""
	}
	request := fmt.Sprintf(retroRequest, count, count)
	if _, err := exec.LookPath("bd"); err == nil {
		request += beadsRequest
	}
	return request
}

const recountRequest = `Your retro doesn't match this session's record, which says: %s. Do no new work. Look at what those steps were, then send your last message again with that count and anything it changes, such as what you worked around.`

// Claude Code shows this text to the person too, so it is short. The labels
// follow the parts of a DEAR retro: Definitions (what broke, worked around),
// Enforcement (checked by), Audit (worked if) and Retro (improve). It must never
// read as a go-ahead: the agent may have stopped to wait for a person.
const retroRequest = `End with a short DEAR retro. The record since your last one says: %s.
Do no new work, and don't take this as anyone's yes. Send your last message again, the result first in a few lines, then:

**Retro:** %s.
- **What broke:** what, and why
- **Worked around:** what you got past without fixing it, even if the work succeeded
- **Checked by:** what catches it from now on, or "nothing yet"
- **Worked if:** the sign that should be gone next time
- **Improve (small, repeated or big; which system):** a change to the tools, instructions or setup

One plain sentence each, and leave out lines with nothing to say: a clean run is the first line alone. If the work isn't done, or waits for an answer, say that first. Use your own words. No secrets, nothing personal.`

// beadsRequest is added where beads is installed, so that no agent has to look.
const beadsRequest = ` Put each idea in beads too, on the bead that already has it if you find one.`

// findConversationFile finds a Claude Code session by its ID. Without an ID it
// finds nothing: any other session's record would give a wrong count.
func findConversationFile(sessionID string) string {
	if sessionID == "" || filepath.Base(sessionID) != sessionID || strings.ContainsAny(sessionID, `/\*?[`) {
		return ""
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	matches, err := fs.Glob(os.DirFS(home), ".claude/projects/*/"+sessionID+".jsonl")
	if err != nil || len(matches) == 0 {
		return ""
	}
	return filepath.Join(home, matches[0])
}
