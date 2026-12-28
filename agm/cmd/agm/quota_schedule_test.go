package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/agm/internal/session"
	"github.com/vbonnet/dear-agent/pkg/llm/quota"
)

func TestQuotaScheduleOptIn(t *testing.T) {
	for _, name := range []string{"install-quota-schedule", "uninstall-quota-schedule"} {
		c, _, err := rootCmd.Find([]string{"admin", name})
		if err != nil || c.Name() != name || c.Flags().Lookup("dry-run") == nil {
			t.Errorf("missing admin %s --dry-run", name)
		}
	}
}

// installSchedule leaves the marker that an installed job keeps beside its file.
func installSchedule(t *testing.T, path string) {
	t.Helper()
	marker := quota.ScheduleMarkerPath(path)
	if err := os.MkdirAll(filepath.Dir(marker), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestQuotaSchedulePrivacyAndWarning(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "latest.json")
	meter := filepath.Join(dir, "codexbar")
	now := time.Now().UTC().Truncate(time.Second)
	reset := now.Add(time.Hour).Format(time.RFC3339)
	fixture := func(at time.Time, pct int, id string) {
		t.Helper()
		payload := fmt.Sprintf(`{"schemaVersion":1,"host":{"codexBarVersion":"0.49.2+secret"},"generatedAt":%q,"providers":[{"id":%q,"identity":{"plan":"secret","accountEmail":"secret@example.net"},"windows":[{"remainingPercent":%d,"resetAt":%q,"label":"secret","kind":"secret"},{"remainingPercent":77}]}]}`, at.Format(time.RFC3339), id, pct, reset)
		script := "#!/bin/sh\n[ \"$*\" = 'dashboard --identity redacted' ] || exit 9\necho '" + payload + "'\n"
		if err := os.WriteFile(meter, []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	var out, warn bytes.Buffer
	run := func(args ...string) error {
		out.Reset()
		warn.Reset()
		c := newQuotaMeterCommand()
		c.SetOut(&out)
		c.SetErr(&warn)
		c.SetContext(t.Context())
		if err := c.ParseFlags(append([]string{"--state-file", path, "--command", meter}, args...)); err != nil {
			return err
		}
		return c.RunE(c, nil)
	}
	installSchedule(t, path)
	at := now.Add(-11 * time.Minute)
	fixture(at, 0, "claude")
	if err := run("--refresh", "--scheduled"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(warn.String(), "overdue") {
		t.Fatalf("the job published an 11-minute-old reading without a word: %q", warn.String())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"secret", "plan", "source", "reason", "label", "kind", "pace", "account", "breaker", "overspending", "token"} {
		if strings.Contains(strings.ToLower(string(data)+out.String()+warn.String()), s) {
			t.Fatalf("unexpected %q in scheduled output", s)
		}
	}
	if !bytes.Contains(data, []byte(reset)) {
		t.Fatal("lost reset time")
	}
	if err := run("--json", "--check"); err == nil || !strings.Contains(err.Error(), "exhausted") || !strings.Contains(warn.String(), "overdue") || !json.Valid(out.Bytes()) {
		t.Fatalf("check %v, warning %q, output %q", err, warn.String(), out.String())
	}
	fixture(at.Add(-time.Minute), 98, "claude")
	if err := run("--refresh", "--scheduled"); err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("unsafe publication: %v", err)
	}
	if after, e := os.ReadFile(path); e != nil || !bytes.Equal(data, after) {
		t.Fatal("replaced last good reading")
	}
	// A dashboard that has lost Claude and names only a tool this package
	// doesn't know: the empty plan stays empty, from its own sample, and the
	// tool's name goes nowhere.
	fixture(now, 98, "secret")
	if err := run("--refresh", "--scheduled"); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(after)+out.String()+warn.String(), "secret") {
		t.Fatalf("unsafe publication: %v", err)
	}
	s, err := quota.ReadStateFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if p, _ := s.Provider("anthropic"); len(s.Providers) != 1 || p.BreakerState != string(quota.BreakerOpen) || !p.UpdatedAt.Equal(at) {
		t.Fatalf("lost the exhausted plan: %+v", s.Providers)
	}
	fixture(now, 99, "claude")
	if err := run("--refresh", "--scheduled"); err != nil {
		t.Fatal(err)
	}
	if err := run("--check"); err != nil || warn.Len() != 0 {
		t.Fatalf("recovery: %v, %s", err, warn.String())
	}
}

func TestQuotaScheduleAdmissionWarning(t *testing.T) {
	t.Setenv(quota.SpawnGateOverrideEnvVar, "")
	at := time.Now().UTC()
	state := &quota.State{Scheduled: true, GeneratedAt: at, Providers: []quota.ProviderState{{Family: "openai", Readable: true, BreakerState: "open"}}}
	var warning string
	gate := quota.SpawnGate{Path: "unused", MaxAge: quota.DefaultMaxSnapshotAge, ReadState: func(string) (*quota.State, error) { return state, nil }, FamilyForModel: func(string) string { return "openai" }, Warn: func(msg string) { warning = msg }}
	for _, tc := range []struct {
		age   int
		allow bool
		want  string
	}{{6, false, ""}, {10, false, "overdue"}, {14, false, "overdue"}, {16, true, "without checking"}} {
		warning = ""
		gate.Now = func() time.Time { return at.Add(time.Duration(tc.age) * time.Minute) }
		if got := gate.AllowSpawn("model"); got.Allowed != tc.allow || (tc.want == "" && warning != "") || !strings.Contains(warning, tc.want) {
			t.Errorf("age %d allowed %v warning %q", tc.age, got.Allowed, warning)
		}
	}
}

func TestQuotaScheduleLifecycle(t *testing.T) {
	for _, platform := range []string{"darwin", "linux"} {
		t.Run(platform, func(t *testing.T) {
			dir := t.TempDir()
			home := filepath.Join(dir, "R&D 50% $TMP")
			t.Setenv("HOME", home)
			t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
			t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
			t.Setenv("PATH", dir)
			log := filepath.Join(dir, "calls")
			t.Setenv("CALLS", log)
			for _, name := range []string{"launchctl", "systemctl", "codexbar"} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\necho \"$*\" >> \"$CALLS\"\nexit \"${FAIL:-0}\"\n"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			var out, details bytes.Buffer
			run := func(remove, dry bool) error {
				out.Reset()
				details.Reset()
				c := newQuotaScheduleCommand(platform, remove)
				c.SetContext(t.Context())
				c.SetOut(&out)
				c.SetErr(&details)
				if err := c.ParseFlags([]string{fmt.Sprintf("--dry-run=%t", dry)}); err != nil {
					t.Fatal(err)
				}
				return c.RunE(c, nil)
			}
			files := []string{filepath.Join(home, "Library/LaunchAgents/com.dear-agent.quota-refresh.plist")}
			want := []string{"<integer>300</integer>", "RunAtLoad", "R&amp;D", "WorkingDirectory"}
			actions := []string{"bootstrap gui/", "bootout gui/"}
			if platform == "linux" {
				base := filepath.Join(home, "config/systemd/user/dear-agent-quota-refresh")
				files = []string{base + ".service", base + ".timer"}
				want = []string{"OnUnitActiveSec=300s", "OnActiveSec=", "50%%", "Type=oneshot", "timers.target"}
				actions = []string{"--user daemon-reload", "--user enable --now", "--user disable --now", "--user stop"}
			}
			files = append(files, filepath.Join(home, "state/dear-agent/quota/refresh-schedule"))
			if err := run(false, true); err != nil {
				t.Fatal(err)
			}
			preview := out.String()
			for _, s := range append(want, "--scheduled", "--refresh", "--state-file", "state/dear-agent/quota/latest.json", filepath.Join(dir, "codexbar")) {
				if !strings.Contains(preview, s) {
					t.Errorf("preview missing %q: %s", s, preview)
				}
			}
			for _, p := range []string{home, log} {
				if _, err := os.Stat(p); !os.IsNotExist(err) {
					t.Fatalf("dry run touched %s", p)
				}
			}
			if err := run(false, false); err != nil {
				t.Fatal(err)
			}
			var written strings.Builder
			for _, path := range files {
				body, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				written.Write(body)
			}
			if preview != written.String() {
				t.Fatal("preview and installed bytes differ")
			}
			before, _ := os.ReadFile(log)
			if err := run(true, true); err != nil {
				t.Fatal(err)
			}
			after, _ := os.ReadFile(log)
			if !bytes.Equal(before, after) {
				t.Fatal("dry uninstall called scheduler")
			}
			for _, p := range files {
				if _, e := os.Stat(p); e != nil || !strings.Contains(details.String(), p) {
					t.Fatal("bad uninstall preview", p)
				}
			}
			t.Setenv("FAIL", "1")
			if run(true, false) == nil {
				t.Fatal("hidden unload failure")
			}
			for _, p := range files {
				if _, e := os.Stat(p); e != nil {
					t.Fatal(e)
				}
			}
			t.Setenv("FAIL", "0")
			if err := os.Remove(filepath.Join(dir, "codexbar")); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := run(true, false); err != nil {
					t.Fatal(err)
				}
			}
			calls, _ := os.ReadFile(log)
			for _, s := range actions {
				if !strings.Contains(string(calls), s) {
					t.Errorf("missing action %q in %s", s, calls)
				}
			}
			for _, p := range files {
				if _, err := os.Stat(p); !os.IsNotExist(err) {
					t.Errorf("left %s", p)
				}
			}
		})
	}
}

func TestQuotaScheduleStatusLine(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	path, err := quota.DefaultStateFilePath()
	if err != nil {
		t.Fatal(err)
	}
	installSchedule(t, path)
	initial := statusLineFormat
	statusLineFormat = "session"
	t.Cleanup(func() { statusLineFormat = initial })
	for _, tc := range []struct {
		age  int
		want string
	}{{1, "session"}, {11, "[quota refresh overdue] session"}, {17, "[quota stale] session"}} {
		s := &quota.State{GeneratedAt: time.Now().Add(-time.Duration(tc.age) * time.Minute), Providers: []quota.ProviderState{{Family: "gemini", Readable: true, Windows: []quota.WindowState{{RemainingPercent: 21}}}}}
		if err := quota.WriteScheduledState(path, s); err != nil {
			t.Fatal(err)
		}
		got := captureStdout(t, func() {
			if err := outputTemplate(&session.StatusLineData{}); err != nil {
				t.Error(err)
			}
		})
		if got != tc.want {
			t.Errorf("age %d got %q want %q", tc.age, got, tc.want)
		}
	}
}

func TestQuotaScheduleActivationFailure(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("PATH", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("XDG_STATE_HOME", filepath.Join(dir, "state"))
	for _, name := range []string{"systemctl", "codexbar"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	c := newQuotaScheduleCommand("linux", false)
	c.SetContext(t.Context())
	if err := c.RunE(c, nil); err == nil {
		t.Fatal("reported success after manager failed")
	}
	unit := filepath.Join(dir, "systemd/user/dear-agent-quota-refresh.timer")
	if _, err := os.Stat(unit); !os.IsNotExist(err) {
		t.Fatal("left timer after failed install")
	}
	if err := os.WriteFile(unit, []byte("user content"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := c.RunE(c, nil); err == nil || !strings.Contains(err.Error(), "unmanaged") {
		t.Fatalf("expected ownership error: %v", err)
	}
}

func TestScheduledRefreshHonorsLastSourceOptOut(t *testing.T) {
	dir := t.TempDir()
	path, meter := filepath.Join(dir, "latest.json"), filepath.Join(dir, "codexbar")
	now := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	refresh := func(at time.Time, enabled bool) *quota.State {
		t.Helper()
		data := fmt.Sprintf(`{"schemaVersion":1,"host":{"codexBarVersion":"0.49.2"},"generatedAt":%q,"providers":[
			{"id":"antigravity","enabled":%t,"windows":[{"label":"Gemini","remainingPercent":0},
			{"label":"Claude/GPT private-label","remainingPercent":0}]}]}`, at.Format(time.RFC3339), enabled)
		if err := os.WriteFile(meter, []byte("#!/bin/sh\ncat <<'EOF'\n"+data+"\nEOF\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		cmd := newQuotaMeterCommand()
		cmd.SetContext(t.Context())
		if err := cmd.ParseFlags([]string{"--refresh", "--scheduled", "--state-file", path, "--command", meter}); err != nil {
			t.Fatal(err)
		}
		if err := cmd.RunE(cmd, nil); err != nil {
			t.Fatal(err)
		}
		got, err := quota.ReadStateFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	before := refresh(now.Add(-time.Minute), true)
	after := refresh(now, false)
	for _, family := range []string{"gemini", quota.PartnerFamily} {
		if p, ok := before.Provider(family); !ok || p.BreakerState != "open" {
			t.Fatalf("missing initial refusal for %s: %+v", family, p)
		}
		if p, ok := after.Provider(family); !ok || p.Availability != string(quota.AvailabilityDisabled) ||
			p.Readable || p.BreakerState == "open" || p.RefusedUntil != nil {
			t.Errorf("opt-out lost for %s: %+v", family, p)
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil || bytes.Contains(raw, []byte("private-label")) || bytes.Contains(raw, []byte("remainingPercent")) {
		t.Errorf("disabled source retained diagnostic data: %s (%v)", raw, err)
	}
}

// CodexBar meters many tools. One this package has no family for must cost the
// schedule that one row, not the readings the guardrail runs on.
func TestScheduledRefreshSkipsPlansItCannotName(t *testing.T) {
	dir := t.TempDir()
	path, meter := filepath.Join(dir, "latest.json"), filepath.Join(dir, "codexbar")
	payload := fmt.Sprintf(`{"schemaVersion":1,"host":{"codexBarVersion":"0.49.2"},"generatedAt":%q,"providers":[
		{"id":"editor-x","windows":[{"remainingPercent":80}]},
		{"id":"claude","enabled":true,"error":{"message":"sign in"},"windows":[]},
		{"id":"codex","windows":[{"remainingPercent":55}]}]}`, time.Now().UTC().Add(-time.Minute).Format(time.RFC3339))
	if err := os.WriteFile(meter, []byte("#!/bin/sh\ncat <<'EOF'\n"+payload+"\nEOF\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	c := newQuotaMeterCommand()
	c.SetContext(t.Context())
	if err := c.ParseFlags([]string{"--refresh", "--scheduled", "--state-file", path, "--command", meter}); err != nil {
		t.Fatal(err)
	}
	if err := c.RunE(c, nil); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "editor-x") {
		t.Errorf("stored a provider name that isn't a fixed family: %s", data)
	}
	got, err := quota.ReadStateFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if p, ok := got.Provider("openai"); !ok || p.RemainingPercent != 55 {
		t.Errorf("lost the Codex reading: %+v", got.Providers)
	}
}

// The tmux badge and the warnings mean "the job you installed has stopped".
// Without a job they would never clear.
func TestQuotaWarningsNeedASchedule(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(dir, "state"))
	t.Setenv("PATH", dir)
	for _, name := range []string{"systemctl", "codexbar"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	path, err := quota.DefaultStateFilePath()
	if err != nil {
		t.Fatal(err)
	}
	old := &quota.State{
		Version: quota.StateFileVersion, GeneratedAt: time.Now().Add(-time.Hour),
		Providers: []quota.ProviderState{{Family: "openai", Readable: true, Windows: []quota.WindowState{{RemainingPercent: 50}}}},
	}
	warning := func() string {
		var b bytes.Buffer
		c := newQuotaMeterCommand()
		c.SetErr(&b)
		warnQuotaRefresh(c)
		return b.String()
	}
	if err := quota.WriteStateFile(path, old); err != nil {
		t.Fatal(err)
	}
	if got := warning(); got != "" {
		t.Errorf("one manual refresh left a lasting warning: %q", got)
	}

	schedule := func(remove, dry bool) {
		t.Helper()
		c := newQuotaScheduleCommand("linux", remove)
		c.SetContext(t.Context())
		c.SetOut(&bytes.Buffer{})
		c.SetErr(&bytes.Buffer{})
		if err := c.ParseFlags([]string{fmt.Sprintf("--dry-run=%t", dry)}); err != nil {
			t.Fatal(err)
		}
		if err := c.RunE(c, nil); err != nil {
			t.Fatal(err)
		}
	}
	schedule(false, true)
	if got := warning(); got != "" {
		t.Errorf("a dry run counted as an install: %q", got)
	}
	schedule(false, false)
	// Whoever wrote the last reading, an old one means that the job stopped.
	for name, write := range map[string]func(string, *quota.State) error{"job": quota.WriteScheduledState, "manual refresh": quota.WriteStateFile} {
		if err := write(path, old); err != nil {
			t.Fatal(err)
		}
		if got := warning(); !strings.Contains(got, "quota stale") {
			t.Errorf("a stopped job is not reported after a reading by the %s: %q", name, got)
		}
	}
	// So does no reading at all, counted from the install.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if got := warning(); got != "" {
		t.Errorf("a job installed just now is already overdue: %q", got)
	}
	installed := time.Now().Add(-11 * time.Minute)
	if err := os.Chtimes(quota.ScheduleMarkerPath(path), installed, installed); err != nil {
		t.Fatal(err)
	}
	if got := warning(); !strings.Contains(got, "overdue") {
		t.Errorf("a job that never published is not reported: %q", got)
	}

	if err := quota.WriteStateFile(path, old); err != nil {
		t.Fatal(err)
	}
	schedule(true, true)
	if got := warning(); !strings.Contains(got, "quota stale") {
		t.Errorf("a dry uninstall switched the warning off: %q", got)
	}
	schedule(true, false)
	if got := warning(); got != "" {
		t.Errorf("uninstalling left a lasting warning: %q", got)
	}
	if _, err := quota.ReadStateFile(path); err != nil {
		t.Errorf("uninstalling took someone's manual reading: %v", err)
	}
	// A marker whose job is gone must not block a new install.
	installSchedule(t, path)
	if err := os.WriteFile(quota.ScheduleMarkerPath(path), []byte("# "+quotaOwner+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "systemctl"), []byte("#!/bin/sh\n[ \"$2\" != disable ]\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	schedule(false, false)
}

func TestScheduledRefreshTakesNoOutputOptions(t *testing.T) {
	for _, args := range [][]string{{"--scheduled"}, {"--refresh", "--scheduled", "--json"}, {"--refresh", "--scheduled", "--check"}, {"--refresh", "--scheduled", "--family", "openai"}} {
		path := filepath.Join(t.TempDir(), "latest.json")
		c := newQuotaMeterCommand()
		c.SetContext(t.Context())
		if err := c.ParseFlags(append(args, "--state-file", path, "--command", "/nonexistent/codexbar")); err != nil {
			t.Fatal(err)
		}
		if err := c.RunE(c, nil); err == nil || !strings.Contains(err.Error(), "--scheduled requires --refresh") {
			t.Errorf("%v: %v", args, err)
		}
	}
}

// The compact file leaves out tools this package has no family for, so the job
// can't renew them and an old sample of one says nothing about the job.
func TestScheduledWarningIgnoresPlansItCannotName(t *testing.T) {
	dir := t.TempDir()
	path, meter := filepath.Join(dir, "latest.json"), filepath.Join(dir, "codexbar")
	now := time.Now().UTC()
	payload := fmt.Sprintf(`{"schemaVersion":1,"host":{"codexBarVersion":"0.49.2"},"generatedAt":%q,"providers":[
		{"id":"editor-x","updatedAt":%q,"windows":[{"remainingPercent":80}]},
		{"id":"codex","windows":[{"remainingPercent":55}]}]}`, now.Add(-time.Second).Format(time.RFC3339), now.Add(-12*time.Minute).Format(time.RFC3339))
	if err := os.WriteFile(meter, []byte("#!/bin/sh\ncat <<'EOF'\n"+payload+"\nEOF\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	installSchedule(t, path)
	for _, args := range [][]string{{"--refresh", "--scheduled"}, {"--refresh"}} {
		var warn bytes.Buffer
		c := newQuotaMeterCommand()
		c.SetContext(t.Context())
		c.SetOut(&bytes.Buffer{})
		c.SetErr(&warn)
		if err := c.ParseFlags(append(args, "--state-file", path, "--command", meter)); err != nil {
			t.Fatal(err)
		}
		if err := c.RunE(c, nil); err != nil {
			t.Fatal(err)
		}
		s, err := quota.ReadStateFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := warn.String() + s.RefreshStatus(now); got != "" {
			t.Errorf("%v: %q", args, got)
		}
	}
}

// fakeManager puts a launchctl, a systemctl and a codexbar on PATH. Each logs
// its arguments and then runs script.
func fakeManager(t *testing.T, script string) (home string, calls func() string, run func(platform string, remove bool) error) {
	t.Helper()
	dir := t.TempDir()
	home = filepath.Join(dir, "home")
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	t.Setenv("PATH", dir)
	log := filepath.Join(dir, "calls")
	t.Setenv("CALLS", log)
	for _, name := range []string{"launchctl", "systemctl", "codexbar"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\necho \"$*\" >> \"$CALLS\"\n"+script+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	calls = func() string {
		data, _ := os.ReadFile(log)
		_ = os.Remove(log)
		return string(data)
	}
	run = func(platform string, remove bool) error {
		c := newQuotaScheduleCommand(platform, remove)
		c.SetContext(t.Context())
		c.SetOut(&bytes.Buffer{})
		c.SetErr(&bytes.Buffer{})
		return c.RunE(c, nil)
	}
	return home, calls, run
}

// systemctl refuses to disable a timer whose file is missing, and to stop a
// unit it never loaded. Neither may trap a half-installed job.
func TestQuotaScheduleRecoversFromAHalfInstalledJob(t *testing.T) {
	const systemctl = `timer="$XDG_CONFIG_HOME/systemd/user/dear-agent-quota-refresh.timer"
case "$2" in
enable) echo yes > "$HOME/enabled" ;;
disable) [ -e "$timer" ] || exit 1; echo no > "$HOME/enabled" ;;
stop) exit 5 ;;
esac`
	for _, missing := range []string{".timer", ".service"} {
		for _, remove := range []bool{true, false} {
			t.Run(fmt.Sprintf("without %s, remove %t", missing, remove), func(t *testing.T) {
				home, _, run := fakeManager(t, systemctl)
				base := filepath.Join(home, "config/systemd/user/dear-agent-quota-refresh")
				if err := run("linux", false); err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(base + missing); err != nil {
					t.Fatal(err)
				}
				if err := run("linux", remove); err != nil {
					t.Fatal(err)
				}
				for _, ext := range []string{".timer", ".service"} {
					if _, err := os.Stat(base + ext); os.IsNotExist(err) != remove {
						t.Errorf("%s: %v", ext, err)
					}
				}
				// A timer that is still there can be turned off, and has to be, or
				// the next login would start it.
				want := map[bool]string{true: "no\n", false: "yes\n"}[remove]
				if got, err := os.ReadFile(filepath.Join(home, "enabled")); err != nil || missing == ".service" && string(got) != want {
					t.Errorf("enabled: %q (%v), want %q", got, err, want)
				}
			})
		}
	}
}

// A reinstall that can't start must leave the job that was there running, on
// the files it had.
func TestQuotaScheduleReinstallRollsBack(t *testing.T) {
	// PATH has only the fakes, so this keeps to what the shell can do itself.
	home, _, run := fakeManager(t, `case "$2" in
disable) echo stopped > "$HOME/job" ;;
enable) if [ -e "$HOME/refuse" ] && [ ! -e "$HOME/refused" ]; then : > "$HOME/refused"; exit 1; fi; echo running > "$HOME/job" ;;
esac`)
	base := filepath.Join(home, "config/systemd/user/dear-agent-quota-refresh")
	if err := run("linux", false); err != nil {
		t.Fatal(err)
	}
	const older = "# " + quotaOwner + "\n# as an older agm wrote it\n"
	for _, ext := range []string{".service", ".timer"} {
		if err := os.WriteFile(base+ext, []byte(older), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// The marker is the installer's own note. Losing it is no reason to leave a
	// stopped job stopped.
	if err := os.Remove(filepath.Join(home, "state/dear-agent/quota/refresh-schedule")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "refuse"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run("linux", false); err == nil {
		t.Fatal("reported success after the manager refused")
	}
	for _, ext := range []string{".service", ".timer"} {
		if body, err := os.ReadFile(base + ext); err != nil || string(body) != older {
			t.Errorf("%s wasn't restored (%v): %s", ext, err, body)
		}
	}
	if got, err := os.ReadFile(filepath.Join(home, "job")); err != nil || string(got) != "running\n" {
		t.Errorf("the earlier job is %q (%v), want it running", got, err)
	}
}

// systemd keeps units in memory, so a first install that failed is only gone
// once the manager has looked again.
func TestQuotaScheduleFailedInstallIsForgotten(t *testing.T) {
	_, calls, run := fakeManager(t, `[ "$2" != enable ]`)
	if err := run("linux", false); err == nil {
		t.Fatal("reported success after the manager refused")
	}
	if got := calls(); !strings.HasSuffix(got, "--user stop dear-agent-quota-refresh.service\n--user daemon-reload\n") {
		t.Errorf("no reload after removing the units:\n%s", got)
	}
}

// launchctl exits 3 when the agent's file is there but the agent isn't loaded,
// as after a bootout by hand.
func TestQuotaScheduleHandlesAMissingLaunchdJob(t *testing.T) {
	home, calls, run := fakeManager(t, `[ "$1" != bootout ] || exit 3`)
	plist := filepath.Join(home, "Library/LaunchAgents/com.dear-agent.quota-refresh.plist")
	for range 2 {
		if err := run("darwin", false); err != nil {
			t.Fatal(err)
		}
	}
	if got := calls(); strings.Count(got, "bootstrap") != 2 || strings.Count(got, "bootout") != 1 {
		t.Errorf("reinstall calls:\n%s", got)
	}
	if err := run("darwin", true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(plist); !os.IsNotExist(err) {
		t.Errorf("left %s: %v", plist, err)
	}
}

// Deleting the job's files by hand doesn't unload it. The marker still says that
// there may be a job, so uninstalling has to ask the manager.
func TestQuotaScheduleStopsAJobWhoseFilesAreGone(t *testing.T) {
	for platform, tc := range map[string]struct {
		files []string
		stop  string
	}{
		"darwin": {[]string{"Library/LaunchAgents/com.dear-agent.quota-refresh.plist"}, "bootout gui/"},
		"linux":  {[]string{"config/systemd/user/dear-agent-quota-refresh.timer", "config/systemd/user/dear-agent-quota-refresh.service"}, "--user stop dear-agent-quota-refresh.timer"},
	} {
		t.Run(platform, func(t *testing.T) {
			home, calls, run := fakeManager(t, "")
			if err := run(platform, false); err != nil {
				t.Fatal(err)
			}
			for _, f := range tc.files {
				if err := os.Remove(filepath.Join(home, f)); err != nil {
					t.Fatal(err)
				}
			}
			calls()
			if err := run(platform, true); err != nil {
				t.Fatal(err)
			}
			if got := calls(); !strings.Contains(got, tc.stop) {
				t.Errorf("the loaded job was left running:\n%s", got)
			}
			if err := run(platform, true); err != nil || calls() != "" {
				t.Errorf("nothing is left to uninstall, but the manager was asked again (%v)", err)
			}
		})
	}
}

// Stopping takes systemd two steps. When a reinstall fails at the second, the
// first has already switched the timer off, so it has to be switched on again.
// An uninstall that fails there leaves it off, which is what was asked for.
func TestQuotaScheduleFailedStopKeepsTheJob(t *testing.T) {
	_, calls, run := fakeManager(t, `[ "$2" != stop ]`)
	if err := run("linux", false); err != nil {
		t.Fatal(err)
	}
	const on = "--user daemon-reload\n--user enable --now dear-agent-quota-refresh.timer\n"
	for _, remove := range []bool{false, true} {
		calls()
		if err := run("linux", remove); err == nil {
			t.Fatal("reported success after the manager refused")
		}
		if got := calls(); strings.HasSuffix(got, on) == remove {
			t.Errorf("remove %t:\n%s", remove, got)
		}
	}
}

// The compact format has to say which source an entry is from, or the next run
// couldn't tell whether the source that ran out has answered.
func TestScheduledExhaustionIsLiftedOnlyByItsOwnSource(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	path := filepath.Join(t.TempDir(), "latest.json")
	publish := func(age time.Duration, remaining float64, source string) quota.ProviderState {
		t.Helper()
		at := now.Add(-age)
		state := "closed"
		if remaining == 0 {
			state = string(quota.BreakerOpen)
		}
		next := &quota.State{Version: quota.StateFileVersion, GeneratedAt: at, WrittenAt: now, Providers: []quota.ProviderState{{
			Family: "gemini", SourceID: source, UpdatedAt: at, Readable: true, RoutingClass: "healthy", BreakerState: state, RemainingPercent: remaining,
			Windows: []quota.WindowState{{RemainingPercent: remaining}},
		}}}
		if err := publishQuotaWith(path, next, quota.WriteScheduledState); err != nil {
			t.Fatal(err)
		}
		s, err := quota.ReadStateFile(path)
		if err != nil {
			t.Fatal(err)
		}
		p, _ := s.Provider("gemini")
		return p
	}
	publish(3*time.Minute, 0, "gemini")
	if p := publish(2*time.Minute, 90, "antigravity"); p.BreakerState != string(quota.BreakerOpen) || p.SourceID != "gemini" {
		t.Errorf("another source lifted the exhaustion: %+v", p)
	}
	if p := publish(time.Minute, 80, "gemini"); p.BreakerState != "closed" {
		t.Errorf("the source's own recovery was refused: %+v", p)
	}
	// Antigravity's budget for Claude and GPT models is a plan the job can name.
	partner := &quota.State{Version: quota.StateFileVersion, GeneratedAt: now, WrittenAt: now, Providers: []quota.ProviderState{{
		Family: quota.PartnerFamily, SourceID: "antigravity", UpdatedAt: now, Readable: true, Windows: []quota.WindowState{{RemainingPercent: 0}},
	}}}
	if err := quota.WriteScheduledState(path, partner); err != nil {
		t.Fatal(err)
	}
	if s, err := quota.ReadStateFile(path); err != nil {
		t.Error(err)
	} else if p, _ := s.Provider(quota.PartnerFamily); p.BreakerState != string(quota.BreakerOpen) || p.SourceID != "antigravity" {
		t.Errorf("lost the partner budget: %+v", s.Providers)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if p := publish(0, 80, "someone@example.net"); p.SourceID != "" {
		t.Errorf("stored a name that isn't CodexBar's own: %q", p.SourceID)
	}
}

// CodexBar can hand over an old sample inside a new dashboard. With a job
// installed, that is reported whoever asked for the refresh.
func TestManualRefreshWarnsAboutAnOldSample(t *testing.T) {
	for _, tc := range []struct {
		installed bool
		age       time.Duration
		want      string
	}{{true, 11 * time.Minute, "overdue"}, {true, 3 * time.Minute, ""}, {false, 11 * time.Minute, ""}} {
		dir := t.TempDir()
		path, meter := filepath.Join(dir, "latest.json"), filepath.Join(dir, "codexbar")
		now := time.Now().UTC()
		script := fmt.Sprintf(`#!/bin/sh
[ "$1" = dashboard ] && echo '{"schemaVersion":1,"host":{"codexBarVersion":"0.49.2"},"generatedAt":%q,"providers":[{"id":"codex","updatedAt":%q,"windows":[{"remainingPercent":55}]}]}'
`, now.Format(time.RFC3339), now.Add(-tc.age).Format(time.RFC3339))
		if err := os.WriteFile(meter, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		if tc.installed {
			installSchedule(t, path)
		}
		for _, args := range [][]string{{"--refresh"}, nil} {
			var warn bytes.Buffer
			c := newQuotaMeterCommand()
			c.SetOut(&bytes.Buffer{})
			c.SetErr(&warn)
			c.SetContext(t.Context())
			if err := c.ParseFlags(append([]string{"--state-file", path, "--command", meter}, args...)); err != nil {
				t.Fatal(err)
			}
			if err := c.RunE(c, nil); err != nil {
				t.Fatal(err)
			}
			if got := warn.String(); (got != "") != (tc.want != "") || !strings.Contains(got, tc.want) {
				t.Errorf("%+v, %v: warning %q", tc, args, got)
			}
		}
	}
}

// One plan's sample can run out while another's is fresh. The command goes on to
// answer for the fresh one, and still says that something has stopped.
func TestQuotaMeterWarnsAboutAPlanThatHasRunOut(t *testing.T) {
	path := filepath.Join(t.TempDir(), "latest.json")
	now := time.Now().UTC()
	plan := func(family, tool string, age time.Duration) quota.ProviderState {
		return quota.ProviderState{Family: family, SourceID: tool, UpdatedAt: now.Add(-age), Readable: true, Windows: []quota.WindowState{{RemainingPercent: 60}}}
	}
	installSchedule(t, path)
	for age, want := range map[time.Duration]string{time.Minute: "", 16 * time.Minute: "quota stale"} {
		state := &quota.State{GeneratedAt: now, WrittenAt: now, Providers: []quota.ProviderState{plan("gemini", "antigravity", age), plan("openai", "codex", 0)}}
		if err := quota.WriteScheduledState(path, state); err != nil {
			t.Fatal(err)
		}
		var warn bytes.Buffer
		c := newQuotaMeterCommand()
		c.SetOut(&bytes.Buffer{})
		c.SetErr(&warn)
		c.SetContext(t.Context())
		if err := c.ParseFlags([]string{"--state-file", path}); err != nil {
			t.Fatal(err)
		}
		if err := c.RunE(c, nil); err != nil {
			t.Fatal(err)
		}
		if got := warn.String(); (got != "") != (want != "") || !strings.Contains(got, want) {
			t.Errorf("sampled %s ago: warning %q, want %q", age, got, want)
		}
	}
}

// The compact format has no burn rates. A refusal based on one still stands in
// it when no newer sample came, for as long as it would have in the full format.
func TestScheduledRefreshKeepsARefusalOnBurnRate(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	reading := func(providers ...quota.ProviderQuota) *quota.State {
		t.Helper()
		snapshot := &quota.Snapshot{GeneratedAt: now, Providers: providers}
		meter := quota.New(quota.Options{Reader: snapshotReader{snapshot}, RefreshInterval: -1, Now: func() time.Time { return now }})
		if _, err := meter.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		return quota.BuildState(snapshot, meter, quota.NewBreaker(meter, quota.BreakerPolicy{}), now)
	}
	const ages = 13 * time.Minute // when a sample from two minutes ago is at the limit
	resets := 5 * time.Minute
	plan := func(family, source string, at time.Time, session, weekly float64, pace *quota.Pace) quota.ProviderQuota {
		return quota.ProviderQuota{Family: family, SourceID: source, Availability: quota.AvailabilityOK, UpdatedAt: at, Pace: pace, Windows: []quota.Window{
			{ID: "session", RemainingPercent: session, ResetAt: now.Add(resets)},
			{ID: "weekly", RemainingPercent: weekly, ResetAt: now.Add(48 * time.Hour)},
		}}
	}
	overspent := func(window string, others ...*quota.Pace) *quota.Pace {
		return &quota.Pace{Window: window, Summary: "private words", Others: others}
	}
	cases := []struct {
		name            string
		session, weekly float64
		pace            *quota.Pace
		untilReset      bool // over with the session, and otherwise with the sample
	}{
		{"on the session", 18, 60, overspent("session"), true},
		{"on the week", 60, 18, overspent("weekly"), false},
		{"on the session, for the week", 60, 18, overspent("session"), true},
		{"on both", 17, 18, overspent("session", overspent("weekly")), false},
		{"on a window nobody named", 60, 18, overspent(""), false},
		{"empty, and then on the week", 0, 18, overspent("weekly"), false},
		{"empty, with no burn rate", 0, 60, nil, true},
	}
	for _, tc := range cases {
		for _, resets = range []time.Duration{5 * time.Minute, ages - 1, ages, ages + 1, 20 * time.Minute} {
			t.Run(fmt.Sprintf("%s, reset in %s", tc.name, resets), func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "latest.json")
				if err := publishQuotaReading(path, reading(plan("gemini", "gemini", now.Add(-2*time.Minute), tc.session, tc.weekly, tc.pace))); err != nil {
					t.Fatal(err)
				}
				ends := ages + 1
				if tc.untilReset && resets < ends {
					ends = resets
				}
				check := func(label string) {
					t.Helper()
					s, err := quota.ReadStateFile(path)
					if err != nil {
						t.Fatal(err)
					}
					for _, after := range []time.Duration{0, resets - 1, resets, resets + 1, ages - 1, ages, ages + 1, time.Hour} {
						p, _ := s.At(now.Add(after), quota.DefaultMaxSnapshotAge).Provider("gemini")
						if refused := p.BreakerState == string(quota.BreakerOpen); refused != (after < ends) || p.Readable != (after <= ages) {
							t.Errorf("%s, after %s: %s, readable %v (%s)", label, after, p.BreakerState, p.Readable, p.Reason)
						}
					}
				}
				check("manual")
				// It is carried again each time that no newer sample comes, whoever
				// asked for the reading.
				for i, format := range []func(string, *quota.State) error{quota.WriteScheduledState, quota.WriteScheduledState, quota.WriteStateFile} {
					if err := publishQuotaWith(path, reading(plan("openai", "codex", now, 90, 90, nil)), format); err != nil {
						t.Fatal(err)
					}
					if data, err := os.ReadFile(path); err != nil || strings.Contains(string(data), "private") {
						t.Errorf("stored text (%v):\n%s", err, data)
					}
					check(fmt.Sprintf("carried %d", i+1))
				}
				// Its own newer sample lifts it.
				if err := publishQuotaWith(path, reading(plan("gemini", "gemini", now, 60, 60, nil)), quota.WriteScheduledState); err != nil {
					t.Fatal(err)
				}
				if s, err := quota.ReadStateFile(path); err != nil || s.Providers[0].BreakerState != "closed" {
					t.Errorf("still refused: %+v (%v)", s, err)
				}
			})
		}
	}
}
