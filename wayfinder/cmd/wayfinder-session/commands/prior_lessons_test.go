package commands_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/vbonnet/dear-agent/internal/gittest"
	"github.com/vbonnet/dear-agent/wayfinder/cmd/wayfinder-session/internal/status"
)

func TestPriorLessonsCLI(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "wayfinder")
	out, err := exec.CommandContext(t.Context(), "go", "build", "-o", bin, "../../wayfinder").CombinedOutput()
	require.NoError(t, err, "%s", out)

	// This fixture predates the lesson requirement. Supply the remaining CLI
	// metadata and a routing decision so only the lesson record varies.
	fixture, err := os.ReadFile("../internal/validator/testdata/research-valid-100.md")
	require.NoError(t, err)
	research := strings.Replace(string(fixture), "---\n", "---\nwayfinder_session_id: lessons\ncreated_at: 2026-01-01T00:00:00Z\n", 1)
	const section = "\n## Prior lessons\n\nSearched: "
	const search = section + "archive for validation\nFound: "
	for _, tc := range []struct {
		name, lessons  string
		legacy, refuse bool
	}{
		{name: "missing", refuse: true},
		{name: "placeholder", lessons: search + "<lesson>", refuse: true},
		{name: "unfilled source", lessons: section + "archive for <source>\nFound: none", refuse: true},
		{name: "unfilled link", lessons: search + "see <link>", refuse: true},
		{name: "unfilled summary", lessons: search + "<summary> - none", refuse: true},
		{name: "self-closing placeholder", lessons: search + "see <source/>", refuse: true},
		{name: "bare search marker", lessons: section + "+\nFound: none", refuse: true},
		{name: "bare finding marker", lessons: search + "-", refuse: true},
		{name: "definition", lessons: search + "<dfn>retry deadline</dfn> from RETRO-1"},
		{name: "directional text", lessons: search + `<bdi>التجربة</bdi> <bdo dir="ltr">RETRO-2</bdo>`},
		{name: "annotated term", lessons: search + "<ruby>期限<rp>(</rp><rt>きげん</rt><rp>)</rp></ruby>"},
		{name: "machine-readable result", lessons: search + `<data value="1">one prior case</data>`},
		{name: "formatting without an answer", lessons: search + "<dfn><bdi>&nbsp;</bdi></dfn>", refuse: true},
		{name: "unfilled definition", lessons: search + "<dfn>see <source></dfn>", refuse: true},
		{name: "unfilled data", lessons: section + "archive for <data>\nFound: none", refuse: true},
		{name: "self-closing data", lessons: search + "see <data/>", refuse: true},
		{name: "unfilled time", lessons: search + "retry at <time>", refuse: true},
		{name: "unfilled nested term", lessons: search + "<dfn>see <dfn></dfn>", refuse: true},
		{name: "paired data", lessons: search + "<data>one prior case</data>"},
		{name: "nested formatting", lessons: search + "<DFN>retry <dfn>deadline</dfn></DFN>"},
		{name: "implicit ruby ends", lessons: search + "<ruby>期限<rp>(<rt>きげん<rp>)</ruby>"},
		{name: "unfilled annotation", lessons: search + "record <rt>", refuse: true},
		{name: "closing tag in image description", lessons: search + "record <data> ![</data>](result.png)", refuse: true},
		{name: "formatted answer", lessons: search + `<a href="RETRO-1.md"><strong>RETRO-1</strong></a><br/>Check <code>--help</code>`},
		{name: "signed search term", lessons: section + "archive for C++\nFound: -1 means unlimited"},
		{name: "nothing found", lessons: search + "none"},
		{name: "completed before the requirement", legacy: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			st := status.NewStatusV2("lessons", "feature", "M")
			st.UpdatePhase("CHARTER", status.PhaseStatusCompleted, status.OutcomeSuccess)
			st.UpdatePhase("PROBLEM", status.PhaseStatusCompleted, status.OutcomeSuccess)
			st.UpdatePhase("RESEARCH", status.PhaseStatusInProgress, "")
			op, phase := "complete-phase", "RESEARCH"
			if tc.legacy {
				st.UpdatePhase("RESEARCH", status.PhaseStatusCompleted, status.OutcomeSuccess)
				op, phase = "start-phase", "DESIGN"
			}
			st.SetCurrentWaypoint(phase)
			require.NoError(t, st.WriteTo(dir))
			doc := research + "\nDecision: reuse\n" + tc.lessons + "\n"
			require.NoError(t, os.WriteFile(filepath.Join(dir, "RESEARCH-existing-solutions.md"), []byte(doc), 0600))

			cmd := exec.CommandContext(t.Context(), bin, "session", op, phase)
			cmd.Dir = dir
			cmd.Env = append(gittest.Env(t), "GIT_CEILING_DIRECTORIES="+filepath.Dir(dir),
				"ENGRAM_TELEMETRY_PATH="+filepath.Join(dir, "events.jsonl"), "OTEL_EXPORTER_OTLP_ENDPOINT=")
			out, err := cmd.CombinedOutput()
			got, readErr := status.ParseV2FromDir(dir)
			require.NoError(t, readErr)
			if tc.refuse {
				require.Error(t, err)
				require.Contains(t, string(out), "Prior lessons")
				require.Equal(t, "RESEARCH", got.GetCurrentWaypoint())
				require.Equal(t, status.PhaseStatusInProgress, got.GetPhaseStatus("RESEARCH"))
				return
			}
			require.NoError(t, err, "%s", out)
			require.Equal(t, "DESIGN", got.GetCurrentWaypoint())
			require.Equal(t, status.PhaseStatusCompleted, got.GetPhaseStatus("RESEARCH"))
			if tc.legacy {
				require.Equal(t, status.PhaseStatusInProgress, got.GetPhaseStatus("DESIGN"))
			}
		})
	}
}
