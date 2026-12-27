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
	at := now.Add(-11 * time.Minute)
	fixture(at, 0, "claude")
	if err := run("--refresh", "--scheduled"); err != nil {
		t.Fatal(err)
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
	for _, tc := range []struct {
		at time.Time
		id string
	}{{at.Add(-time.Minute), "claude"}, {now, "secret"}} {
		fixture(tc.at, 98, tc.id)
		err := run("--refresh", "--scheduled")
		if err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatalf("unsafe publication: %v", err)
		}
		after, e := os.ReadFile(path)
		if e != nil || !bytes.Equal(data, after) {
			t.Fatal("replaced last good reading")
		}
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
	state := &quota.State{GeneratedAt: at, Providers: []quota.ProviderState{{Family: "openai", Readable: true, BreakerState: "open"}}}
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
			var written string
			for _, path := range files {
				body, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				written += string(body)
			}
			if preview != written {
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
