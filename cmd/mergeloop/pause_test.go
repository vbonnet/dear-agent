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
	if opts.maxMergesPerTick != 1 || opts.maxMergesPerDay != 10 {
		t.Errorf("caps = %d/tick %d/day, want 1 and 10", opts.maxMergesPerTick, opts.maxMergesPerDay)
	}
	if opts.maxUpdates != 2 {
		t.Errorf("max updates in flight = %d, want 2", opts.maxUpdates)
	}
	if opts.pauseVariable != DefaultPauseVariable || !strings.HasSuffix(opts.pauseFile, "mergeloop.paused") {
		t.Errorf("pause defaults = %q, %q", opts.pauseVariable, opts.pauseFile)
	}
}

func TestNewDriverWiresKillSwitchAndCaps(t *testing.T) {
	t.Setenv("DEAR_AGENT_STATE_DIR", t.TempDir())
	var opts options
	fs := newMergeLoopFlagSet("tick", &opts)
	if err := fs.Parse([]string{"--max-merges-per-day", "4", "--pause-variable", ""}); err != nil {
		t.Fatal(err)
	}
	d, err := newDriver("o/r", opts)
	if err != nil {
		t.Fatalf("newDriver: %v", err)
	}
	if d.MaxUpdatesInFlight != 2 {
		t.Errorf("driver max updates in flight = %d, want 2", d.MaxUpdatesInFlight)
	}
	if d.MaxMergesPerTick != 1 || d.MaxMergesPerDay != 4 || d.Budget == nil || d.Pause == nil {
		t.Errorf("driver caps=%d/%d budget=%v pause=%v", d.MaxMergesPerTick, d.MaxMergesPerDay, d.Budget, d.Pause)
	}
	if paused, _, err := d.Pause.Paused(context.Background()); paused || err != nil {
		t.Errorf("fresh state dir: paused=%v err=%v, want running", paused, err)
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
	// MLC-23: a failure safe-merge marks as not requested returns the allowance.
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
	// GitHub accepted the request, so it must keep the allowance spent.
	for _, unmarked := range []error{
		errors.New("soak window not elapsed"),
		fmt.Errorf("merge completion: watch timeout after 1ms: last error: %w", errors.New("merge is pending")),
	} {
		if got := classifyMergeError(unmarked); errors.Is(got, mergeloop.ErrMergeNotStarted) || errors.Is(got, mergeloop.ErrNotReady) {
			t.Errorf("unmarked %q must keep the allowance: got %v", unmarked, got)
		}
	}
	other := errors.New("merge confirmation timed out")
	if got := classifyMergeError(other); errors.Is(got, mergeloop.ErrMergeNotStarted) || errors.Is(got, mergeloop.ErrNotReady) {
		t.Errorf("ambiguous error must keep the allowance: got %v", got)
	}
}
