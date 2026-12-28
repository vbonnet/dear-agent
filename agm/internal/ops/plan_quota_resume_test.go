package ops

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/agm/internal/manifest"
)

func TestResumeSessionEmptyPlan(t *testing.T) {
	for _, tc := range []struct {
		name    string
		harness string
		family  string
		running bool
	}{
		{"cold resume", "codex-cli", "openai", false},
		{"legacy model", "agy", "gemini", false},
		{"existing pane", "codex-cli", "openai", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			emptyPlan(t, tc.family)
			store, m, pane := setupResumeOperation(t, tc.harness, tc.running)
			if tc.harness == "agy" {
				// Successful resumes migrate this legacy model in storage.
				m.Model = "gemini-2.5-flash"
				m.Agy = &manifest.Agy{ConversationID: "agy-conversation-id"}
				if err := store.UpdateSession(m); err != nil {
					t.Fatal(err)
				}
			}
			before, err := store.GetSession(m.SessionID)
			if err != nil {
				t.Fatal(err)
			}
			result, err := ResumeSession(
				&OpContext{Context: t.Context(), Storage: store, Tmux: pane},
				&ResumeSessionRequest{SessionID: m.SessionID, ManifestPath: filepath.Join(t.TempDir(), "manifest.yaml")},
			)
			if tc.running {
				if err != nil || result == nil || result.TmuxSessionName != before.Tmux.SessionName {
					t.Fatalf("could not reuse the running pane: result=%+v err=%v", result, err)
				}
			} else {
				wantRefusal(t, err)
				if !strings.Contains(err.Error(), tc.family) {
					t.Fatalf("refusal did not identify the exhausted plan: %v", err)
				}
				after, err := store.GetSession(m.SessionID)
				if err != nil {
					t.Fatal(err)
				}
				if !after.UpdatedAt.Equal(before.UpdatedAt) || after.Tmux.SessionName != before.Tmux.SessionName || after.Model != before.Model {
					t.Error("refusal changed session activity, tmux name or model")
				}
			}
			if result == nil || result.StartedHarness || result.CreatedTmux {
				t.Errorf("resume reported a new runtime: %+v", result)
			}
			if pane.created != 0 || pane.killed || pane.exists != tc.running || len(pane.commands) != 0 {
				t.Errorf("unexpected tmux change: created=%d killed=%v exists=%v commands=%d", pane.created, pane.killed, pane.exists, len(pane.commands))
			}
		})
	}
}
