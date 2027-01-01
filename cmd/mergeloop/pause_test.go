package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/internal/mergeloop"
	"github.com/vbonnet/dear-agent/internal/safegit"
)

func TestRepoVariablePause(t *testing.T) {
	cases := []struct {
		name    string
		out     string
		err     error
		paused  bool
		wantErr bool
	}{
		{name: "variable absent", err: errors.New("gh api: exit status 1 (gh: Not Found (HTTP 404))")},
		{name: "true", out: `{"name":"MERGELOOP_PAUSED","value":"true"}`, paused: true},
		{name: "mixed case with spaces", out: `{"value":" On "}`, paused: true},
		{name: "one", out: `{"value":"1"}`, paused: true},
		{name: "false", out: `{"value":"false"}`},
		{name: "empty", out: `{"value":""}`},
		{name: "server error fails closed", err: errors.New("gh api: exit status 1 (HTTP 502)"), wantErr: true},
		{name: "garbage fails closed", out: `not json`, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotArgs []string
			p := &repoVariablePause{repo: "o/r", name: DefaultPauseVariable,
				fetch: func(_ context.Context, args []string) ([]byte, error) {
					gotArgs = args
					return []byte(tc.out), tc.err
				}}
			paused, reason, err := p.Paused(context.Background())
			if (err != nil) != tc.wantErr || paused != tc.paused {
				t.Fatalf("paused=%v err=%v, want paused=%v wantErr=%v", paused, err, tc.paused, tc.wantErr)
			}
			if paused && !strings.Contains(reason, DefaultPauseVariable) {
				t.Errorf("reason %q should name the variable", reason)
			}
			if want := "repos/o/r/actions/variables/MERGELOOP_PAUSED"; len(gotArgs) != 2 || gotArgs[1] != want {
				t.Errorf("args = %v, want [api %s]", gotArgs, want)
			}
		})
	}
}

func TestRepoVariablePause_EmptyNameDisabled(t *testing.T) {
	p := &repoVariablePause{repo: "o/r", fetch: func(context.Context, []string) ([]byte, error) {
		t.Fatal("must not call gh when the variable is disabled")
		return nil, nil
	}}
	if paused, _, err := p.Paused(context.Background()); paused || err != nil {
		t.Errorf("paused=%v err=%v", paused, err)
	}
}

func TestMergeLoopFlagDefaults(t *testing.T) {
	var opts options
	fs := newMergeLoopFlagSet("tick", &opts)
	if err := fs.Parse(nil); err != nil {
		t.Fatal(err)
	}
	if opts.maxMergesPerTick != 1 {
		t.Errorf("cap = %d merges per tick, want 1", opts.maxMergesPerTick)
	}
	if opts.maxUpdates != 2 {
		t.Errorf("max updates in flight = %d, want 2", opts.maxUpdates)
	}
	if opts.pauseLabel != DefaultPauseLabel || opts.pauseVariable != DefaultPauseVariable || !strings.HasSuffix(opts.pauseFile, "mergeloop.paused") {
		t.Errorf("pause defaults = %q, %q, %q", opts.pauseLabel, opts.pauseVariable, opts.pauseFile)
	}
}

func TestNewDriverWiresKillSwitchAndCaps(t *testing.T) {
	t.Setenv("DEAR_AGENT_STATE_DIR", t.TempDir())
	var opts options
	fs := newMergeLoopFlagSet("tick", &opts)
	if err := fs.Parse([]string{"--max-merges-per-tick", "4", "--pause-variable", "", "--pause-label", ""}); err != nil {
		t.Fatal(err)
	}
	installCloudGH(t, healthyMainReplies("o/r"))
	d, err := newDriver("o/r", opts)
	if err != nil {
		t.Fatalf("newDriver: %v", err)
	}
	if d.MaxUpdatesInFlight != 2 {
		t.Errorf("driver max updates in flight = %d, want 2", d.MaxUpdatesInFlight)
	}
	if d.MaxMergesPerTick != 4 || d.Pause == nil {
		t.Errorf("driver cap=%d pause=%v", d.MaxMergesPerTick, d.Pause)
	}
	if paused, _, err := d.Pause.Paused(context.Background()); paused || err != nil {
		t.Errorf("fresh state dir: paused=%v err=%v, want running", paused, err)
	}
	installCloudGH(t, nil)
	if _, _, err := d.Pause.Paused(context.Background()); err == nil {
		t.Error("the loop does not look at main's checks")
	}

	// Zero turns the update limit off, so it must reach the driver as zero.
	if err := fs.Parse([]string{"--max-updates-in-flight", "0"}); err != nil {
		t.Fatal(err)
	}
	if d, err = newDriver("o/r", opts); err != nil {
		t.Fatalf("newDriver: %v", err)
	}
	if d.MaxUpdatesInFlight != 0 {
		t.Errorf("driver max updates in flight = %d, want 0", d.MaxUpdatesInFlight)
	}
}

func TestClassifyMergeError(t *testing.T) {
	if classifyMergeError(nil) != nil {
		t.Error("nil must stay nil")
	}
	upd := fmt.Errorf("base-freshness: %w", safegit.ErrBranchUpdateRequested)
	if got := classifyMergeError(upd); !errors.Is(got, mergeloop.ErrMergeNotStarted) || errors.Is(got, mergeloop.ErrNotReady) {
		t.Errorf("branch update: got %v, want ErrMergeNotStarted only", got)
	}
	// MLC-23: a failure safe-merge marks as not requested leaves the tick to the next PR.
	notRequested := fmt.Errorf("selecting merge transport: %w", safegit.ErrMergeNotRequested)
	if got := classifyMergeError(notRequested); !errors.Is(got, mergeloop.ErrMergeNotStarted) || errors.Is(got, mergeloop.ErrNotReady) {
		t.Errorf("stopped before the merge request: got %v, want ErrMergeNotStarted only", got)
	}
	// safe-merge now marks soft gates as not requested too; the soft wait
	// must still win, so the driver defers rather than counting an error.
	softMarked := fmt.Errorf("soak gate: review bot has not posted: %w", safegit.ErrMergeNotRequested)
	if got := classifyMergeError(softMarked); !errors.Is(got, mergeloop.ErrNotReady) {
		t.Errorf("marked soft gate: got %v, want ErrNotReady", got)
	}
	// Without the mark, soft wording proves nothing about whether a merge was
	// requested: a confirmation that timed out reads "merge is pending" after
	// GitHub accepted the request, so it must use up the tick.
	for _, unmarked := range []error{
		errors.New("soak window not elapsed"),
		fmt.Errorf("merge completion: watch timeout after 1ms: last error: %w", errors.New("merge is pending")),
	} {
		if got := classifyMergeError(unmarked); errors.Is(got, mergeloop.ErrMergeNotStarted) || errors.Is(got, mergeloop.ErrNotReady) {
			t.Errorf("unmarked %q must use up the tick: got %v", unmarked, got)
		}
	}
	persona := fmt.Errorf("%w: qa-engineer, HIGH: drops data: %w", safegit.ErrPersonaGate, safegit.ErrMergeNotRequested)
	if got := classifyMergeError(persona); !errors.Is(got, mergeloop.ErrNotReady) {
		t.Errorf("persona block: got %v, want ErrNotReady so the stall clock keeps running", got)
	}
	other := errors.New("merge confirmation timed out")
	if got := classifyMergeError(other); errors.Is(got, mergeloop.ErrMergeNotStarted) || errors.Is(got, mergeloop.ErrNotReady) {
		t.Errorf("ambiguous error must use up the tick: got %v", got)
	}
}

// MLC-26
func TestRepoLabelPause(t *testing.T) {
	const call = "api repos/o/r/issues?state=open&per_page=1&labels=stop+it"
	for _, tc := range []struct {
		name, reply     string
		paused, wantErr bool
	}{
		{"nothing carries it", `[]`, false, false},
		{"an issue carries it", `[{"number":7}]`, true, false},
		{"no list", `null`, false, true},
		{"not a list", `{"message":"x"}`, false, true},
		{"refused", "", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			replies := map[string]string{call: tc.reply}
			if tc.reply == "" {
				replies = nil
			}
			installCloudGH(t, replies)
			paused, reason, err := newRepoLabelPause("o/r", "stop it").Paused(context.Background())
			if (err != nil) != tc.wantErr || paused != tc.paused {
				t.Fatalf("paused = %t, %v, want %t, error %t", paused, err, tc.paused, tc.wantErr)
			}
			if paused && !strings.Contains(reason, "stop it is on #7") {
				t.Errorf("reason = %q, want the label and its holder", reason)
			}
		})
	}
	// GitHub would look for a holder of both labels and find none.
	if _, _, err := newRepoLabelPause("o/r", "stop,it").Paused(context.Background()); err == nil {
		t.Error("a name with a comma was accepted")
	}
	if paused, _, err := newRepoLabelPause("o/r", "").Paused(context.Background()); paused || err != nil {
		t.Errorf("without a name: paused = %t, %v", paused, err)
	}
}

// MLC-27: in a cloud session the variable is unreadable, and only a person's
// choice to do without it lets the loop run.
func TestCloudSessionCannotReadThePauseVariable(t *testing.T) {
	const label = "api repos/o/r/issues?state=open&per_page=1&labels=mergeloop-paused"
	t.Setenv("DEAR_AGENT_STATE_DIR", t.TempDir())
	replies := healthyMainReplies("o/r")
	replies[label] = `[]`
	calls := installCloudGH(t, replies)
	paused := func(args ...string) (bool, error) {
		t.Helper()
		var opts options
		if err := newMergeLoopFlagSet("tick", &opts).Parse(args); err != nil {
			t.Fatal(err)
		}
		d, err := newDriver("o/r", opts)
		if err != nil {
			t.Fatal(err)
		}
		paused, _, err := d.Pause.Paused(context.Background())
		return paused, err
	}
	const labelSwitch, file, flag = `the label "mergeloop-paused"`, "the pause file", "pass --pause-variable="
	for _, tc := range []struct {
		args          []string
		named, silent []string
	}{
		{nil, []string{labelSwitch, file, flag}, nil},
		{[]string{"--pause-label="}, []string{file, flag}, []string{"label"}},
		{[]string{"--pause-file="}, []string{labelSwitch, flag}, []string{"file"}},
		{[]string{"--pause-label=", "--pause-file="}, []string{"no other switch is on"}, []string{flag}},
	} {
		_, err := paused(tc.args...)
		if err == nil {
			t.Fatalf("%v: the variable read as off", tc.args)
		}
		for _, want := range tc.named {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%v: err = %v, want %q named", tc.args, err, want)
			}
		}
		for _, unused := range tc.silent {
			if strings.Contains(err.Error(), unused) {
				t.Errorf("%v: err = %v, want %q left out", tc.args, err, unused)
			}
		}
	}
	if engaged, err := paused("--pause-variable="); engaged || err != nil {
		t.Errorf("paused = %t, %v, want it running on the label", engaged, err)
	}
	if strings.Contains(calls(), "actions/variables") {
		t.Errorf("a refused route was asked: %s", calls())
	}
}

// A pass that the switch stopped partway must not report that it did nothing.
func TestSummaryOfAPausedPass(t *testing.T) {
	early := summary("o/r", mergeloop.TickResult{Paused: true, PauseReason: "stop"}, 0)
	if !strings.HasSuffix(early, "PAUSED (stop), no action taken") {
		t.Errorf("paused at the start: %q", early)
	}
	partway := summary("o/r", mergeloop.TickResult{Paused: true, PauseReason: "stop", OpenPRs: 5, Rebased: 2}, 0)
	if !strings.Contains(partway, "rebased=2") || !strings.Contains(partway, "PAUSED before the next merge (stop)") {
		t.Errorf("paused partway: %q, want its counts and the reason", partway)
	}
}
