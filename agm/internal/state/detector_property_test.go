package state

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/leanovate/gopter"
	"github.com/leanovate/gopter/gen"
	"github.com/leanovate/gopter/prop"
)

// A pane mixes what is on screen now with what scrolled past, so several
// markers often show at once. These tests build panes from real markers in any
// order, and check the priorities in SPEC.md for all of them.

const (
	codexWelcome = "│ >_ OpenAI Codex (v0.145.0) │\n│ model: gpt-5.6 high /model to change │\n" +
		"To get started, describe a task or try /review\n\n"
	codexFooter = "\n\ngpt-5.6 high · ~/src/project"
)

var paneMarkers = map[string]string{
	"permission": "Do you want to proceed?\n❯ 1. Yes\n  2. No",
	"tasks":      "Background tasks\nNo tasks currently running\n↑/↓ to select · Enter to view · ←/Esc to close",
	"survey":     "How's the CLI experience so far? [1] Good [2] Fine [3] Bad [0] Skip",
	"pi ready":   "AGM plan/ready",
	"pi working": "AGM auto/working",
	"claude":     "❯ ",
	"codex":      "›\n\n  gpt-5.5 high · ~/src/project",
	// Codex draws its suggestion dimmed. The same words in plain type are a draft
	// that someone is writing.
	"codex suggestion": codexWelcome + "\x1b[1m›\x1b[0m \x1b[2mRun /review on my current changes\x1b[0m" + codexFooter,
	"codex draft":      codexWelcome + "› Run /review on my current changes" + codexFooter,
	"antigravity":      ">",
	"spinner":          "⣾ Reading the config",
	"agent":            "Launching agent for the logs",
	"loop":             "Checking every 5 minutes",
	"yes or no":        "Overwrite the file? y/N",
	"choice":           "Choose a color:\n1. Red\n2. Blue",
	"prose":            "The config has three sections.",
}

type pane []string

func (p pane) String() string {
	var lines []string
	for _, name := range p {
		lines = append(lines, paneMarkers[name])
	}
	return strings.Join(lines, "\n")
}

func (p pane) has(name string) bool { return slices.Contains(p, name) }

func (p pane) last(names ...string) int {
	for i, name := range slices.Backward(p) {
		if slices.Contains(names, name) {
			return i
		}
	}
	return -1
}

// wantState is the specification, read from the top: who holds the focus, then
// whether a prompt waits, then what the session works on, then what it asks.
func (p pane) wantState(silence time.Duration) State {
	surveyOpen := p.has("survey") && p.last("survey") > p.last("antigravity")
	pi := p.last("pi ready", "pi working")
	codexWaits := p.last("codex", "codex suggestion") == len(p)-1 && len(p) > 0
	switch {
	case p.has("permission"): // AGM-STATE-01
		return StateBlockedPermission
	case p.has("tasks"), surveyOpen: // AGM-STATE-02, AGM-STATE-12
		return StateBackgroundTasksView
	case pi >= 0 && p[pi] == "pi working": // AGM-STATE-13
		return StateThinking
	case pi >= 0, p.has("claude"), codexWaits, p.has("antigravity"): // AGM-STATE-03
		return StateReady
	case p.has("spinner") && p.has("agent"): // AGM-STATE-04
		return StateWaitingAgent
	case p.has("spinner") && p.has("loop"): // AGM-STATE-05
		return StateLooping
	case p.has("spinner"): // AGM-STATE-06
		return StateThinking
	case p.has("yes or no"): // AGM-STATE-07
		return StateBlockedAuth
	case p.has("choice"):
		return StateBlockedInput
	case silence > time.Minute: // AGM-STATE-08
		return StateStuck
	}
	return StateUnknown // AGM-STATE-09
}

func genPane() gopter.Gen {
	names := make([]any, 0, len(paneMarkers))
	for name := range paneMarkers {
		names = append(names, name)
	}
	slices.SortFunc(names, func(a, b any) int { return strings.Compare(a.(string), b.(string)) })
	return gen.SliceOf(gen.OneConstOf(names...)).Map(func(s []string) pane { return s })
}

func TestDetectorProperties(t *testing.T) {
	params := gopter.DefaultTestParameters()
	params.MinSuccessfulTests = 5000
	params.MaxSize = 7 // more markers than that and a dialog hides the rest
	properties := gopter.NewProperties(params)
	d := NewDetector()

	silence := gen.OneConstOf(time.Duration(0), 30*time.Second, 2*time.Minute)
	properties.Property("the state follows the priorities in any pane", prop.ForAll(
		func(p pane, silence time.Duration) string {
			got := d.DetectState(p.String(), time.Now().Add(-silence))
			if want := p.wantState(silence); got.State != want {
				return fmt.Sprintf("state = %s, want %s", got.State, want)
			}
			wantConfidence := "high"
			switch got.State {
			case StateUnknown:
				wantConfidence = "low"
			case StateStuck, StateWaitingAgent, StateLooping:
				wantConfidence = "medium"
			}
			if got.Confidence != wantConfidence || got.Evidence == "" || time.Since(got.Timestamp) > time.Minute {
				return fmt.Sprintf("result = %+v", got)
			}
			return ""
		}, genPane(), silence))

	// AGM-STATE-10: a message is sent exactly when the pane reads as ready.
	properties.Property("delivery agrees with the state", prop.ForAll(
		func(p pane) string {
			state := d.DetectState(p.String(), time.Now()).State
			want := CanReceiveQueue
			switch state {
			case StateReady:
				want = CanReceiveYes
			case StateBlockedPermission:
				want = CanReceiveNo
			case StateBackgroundTasksView:
				want = CanReceiveOverlay
			}
			if got := d.CheckCanReceive(p.String()); got != want {
				return fmt.Sprintf("delivery = %s in state %s", got, state)
			}
			return ""
		}, genPane()))

	properties.TestingRun(t)
}
