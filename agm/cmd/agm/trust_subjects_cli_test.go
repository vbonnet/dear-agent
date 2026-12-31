package main

import (
	"encoding/json"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestTrustSubjectsCLI(t *testing.T) {
	// Run the real entry point in a fresh process for each invocation so
	// Cobra flags, output mode and operator state cannot leak between cases.
	if os.Getenv("AGM_TEST_TRUST_SUBJECTS") == "1" {
		os.Args = append([]string{"agm", "trust", "subjects"}, flag.Args()...)
		main()
		return
	}

	home := t.TempDir()
	logs := filepath.Join(home, ".agm", "trust")
	require.NoError(t, os.MkdirAll(logs, 0o700))
	for name, data := range map[string]string{
		"one": `{"timestamp":"2026-12-01T12:00:00Z","event_type":"success","session_name":"one","harness":"codex-cli","model":"m"}
broken
`,
		"two": `{"timestamp":"2026-12-01T12:00:00Z","event_type":"stall","session_name":"two","harness":"claude-code","model":"m"}
`,
	} {
		require.NoError(t, os.WriteFile(filepath.Join(logs, name+".jsonl"), []byte(data), 0o600))
	}
	exe, err := os.Executable()
	require.NoError(t, err)
	invoke := func(args ...string) *exec.Cmd {
		cmd := exec.CommandContext(t.Context(), exe, append([]string{"-test.run=^" + t.Name() + "$", "--"}, args...)...)
		cmd.Dir = home
		cmd.Env = []string{"AGM_TEST_TRUST_SUBJECTS=1", "HOME=" + home, "TMPDIR=" + home, "GORACE=atexit_sleep_ms=0"}
		return cmd
	}

	type entry struct {
		Subject  string
		Sessions int
		Total    int `json:"total_events"`
		Counts   map[string]int
	}
	checkJSON := func(group string, want []entry, args ...string) {
		t.Helper()
		out, err := invoke(args...).Output()
		require.NoError(t, err, "trust subjects %v", args)
		var report struct {
			By         string
			Entries    []entry
			Incomplete []struct {
				Session string `json:"session_name"`
				Error   string
			}
		}
		require.NoError(t, json.Unmarshal(out, &report), "invalid JSON %q", out)
		require.Equal(t, group, report.By)
		require.ElementsMatch(t, want, report.Entries)
		require.Len(t, report.Incomplete, 1)
		require.Equal(t, "one", report.Incomplete[0].Session)
		require.NotEmpty(t, report.Incomplete[0].Error)
	}
	checkJSON("harness-model", []entry{
		{"codex-cli/m", 1, 1, map[string]int{"success": 1}},
		{"claude-code/m", 1, 1, map[string]int{"stall": 1}},
	})
	checkJSON("model", []entry{
		{"m", 2, 2, map[string]int{"success": 1, "stall": 1}},
	}, "--by", "model", "--output", "json")

	out, err := invoke("--no-agent", "--by", "harness").Output()
	require.NoError(t, err)
	text := strings.Join(strings.Fields(string(out)), " ")
	for _, want := range []string{"claude-code 1 1 stall=1", "codex-cli 1 1 success=1", "lower bound", "one:"} {
		require.Contains(t, text, want)
	}
	for _, args := range [][]string{{"unexpected-session"}, {"--by", "bogus"}} {
		out, err := invoke(args...).Output()
		var exit *exec.ExitError
		require.ErrorAs(t, err, &exit, "trust subjects %v", args)
		require.NotEmpty(t, exit.Stderr)
		require.Empty(t, out)
	}
}
