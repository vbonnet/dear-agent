package workflow

import (
	"context"
	"errors"
	"testing"
	"time"
)

// budgetFakeAI is a minimal AIExecutor used by budget tests. It records the
// last cost it was configured to report and exposes it via CostReporter.
type budgetFakeAI struct {
	out   string
	err   error
	cost  CostEstimate
	calls int
}

func (f *budgetFakeAI) Generate(ctx context.Context, n *AINode, _ map[string]string, _ map[string]string) (string, error) {
	f.calls++
	return f.out, f.err
}

func (f *budgetFakeAI) LastCost() CostEstimate { return f.cost }

func TestMeterChargeOK(t *testing.T) {
	m := NewMeter(0, 0, 0)
	out := m.Charge(&Node{}, CostEstimate{Tokens: 100, Dollars: 0.10}, time.Second)
	if out.Action != "ok" {
		t.Errorf("Action = %q, want ok", out.Action)
	}
	tok, dol := m.Totals()
	if tok != 100 || dol != 0.10 {
		t.Errorf("Totals = %d/%v", tok, dol)
	}
	m = NewMeter(100, 0.10, 0)
	node := &Node{Budget: &Budget{MaxTokens: 100, MaxDollars: 0.10}}
	if got := m.Charge(node, CostEstimate{Tokens: 100, Dollars: 0.10}, time.Second); got.Action != "ok" {
		t.Errorf("exactly at both limits: %v", got)
	}
}

func TestMeterPerNodeFail(t *testing.T) {
	node := &Node{Budget: &Budget{MaxTokens: 50}}
	m := NewMeter(0, 0, 0)
	out := m.Charge(node, CostEstimate{Tokens: 100}, 0)
	if out.Action != "fail" {
		t.Errorf("Action = %q, want fail", out.Action)
	}
}

func TestMeterPerNodeEscalate(t *testing.T) {
	node := &Node{Budget: &Budget{MaxDollars: 1.0, OnOverrun: "escalate"}}
	m := NewMeter(0, 0, 0)
	out := m.Charge(node, CostEstimate{Dollars: 5.0}, 0)
	if out.Action != "escalate" {
		t.Errorf("Action = %q, want escalate", out.Action)
	}
}

func TestMeterPerNodeTruncate(t *testing.T) {
	node := &Node{Budget: &Budget{MaxTokens: 50, OnOverrun: "truncate"}}
	m := NewMeter(0, 0, 0)
	out := m.Charge(node, CostEstimate{Tokens: 100}, 0)
	if out.Action != "truncate" {
		t.Errorf("Action = %q, want truncate", out.Action)
	}
	// The same overrun cannot turn a hard run limit into partial success.
	m = NewMeter(150, 0, 0)
	if first := m.Charge(&Node{}, CostEstimate{Tokens: 75}, 0); first.Action != "ok" {
		t.Fatal(first)
	}
	if got := m.Charge(node, CostEstimate{Tokens: 100}, 0); got.Action != "fail" {
		t.Fatalf("run limit with truncation: %v", got)
	}
}

func TestMeterPerNodeWallclock(t *testing.T) {
	node := &Node{Budget: &Budget{MaxWallclock: 10 * time.Millisecond}}
	m := NewMeter(0, 0, 0)
	out := m.Charge(node, CostEstimate{}, 100*time.Millisecond)
	if out.Action != "fail" {
		t.Errorf("Action = %q, want fail", out.Action)
	}
}

func TestMeterRunLevelFail(t *testing.T) {
	m := NewMeter(150, 0, 0)
	if got := m.Charge(&Node{}, CostEstimate{Tokens: 100}, 0); got.Action != "ok" {
		t.Fatalf("first charge: %v", got)
	}
	if got := m.Charge(&Node{}, CostEstimate{Tokens: 100}, 0); got.Action != "fail" {
		t.Errorf("second charge: %v", got)
	}
}

func TestMeterRunLevelDollars(t *testing.T) {
	m := NewMeter(0, 1.0, 0)
	if first := m.Charge(&Node{}, CostEstimate{Dollars: 0.75}, 0); first.Action != "ok" {
		t.Fatal(first)
	}
	out := m.Charge(&Node{}, CostEstimate{Dollars: 0.50}, 0)
	if out.Action != "fail" {
		t.Errorf("Action = %q, want fail", out.Action)
	}
}

func TestMeterRunLevelWallclock(t *testing.T) {
	m := NewMeter(0, 0, time.Millisecond)
	now := time.Now()
	m.startedAt = now.Add(-time.Second) // pretend we started 1s ago
	m.Now = func() time.Time { return now }
	out := m.Charge(&Node{}, CostEstimate{}, 0)
	if out.Action != "fail" {
		t.Errorf("Action = %q, want fail", out.Action)
	}
}

func TestMeteredAIExecutorOK(t *testing.T) {
	inner := &budgetFakeAI{out: "hi", cost: CostEstimate{Tokens: 10, Dollars: 0.01}}
	meter := NewMeter(0, 0, 0)
	w := &MeteredAIExecutor{Inner: inner, Meter: meter, CurrentNode: &Node{ID: "n", Budget: &Budget{}}}
	out, err := w.Generate(context.Background(), &AINode{}, nil, nil)
	if err != nil || out != "hi" {
		t.Errorf("got (%q,%v)", out, err)
	}
	tok, dol := meter.Totals()
	if tok != 10 || dol != 0.01 {
		t.Errorf("Totals = %d/%v", tok, dol)
	}
}

func TestMeteredAIExecutorFails(t *testing.T) {
	inner := &budgetFakeAI{out: "partial", cost: CostEstimate{Dollars: 5.0}}
	meter := NewMeter(0, 0, 0)
	w := &MeteredAIExecutor{
		Inner:       inner,
		Meter:       meter,
		CurrentNode: &Node{ID: "n", Budget: &Budget{MaxDollars: 1.0}},
	}
	_, err := w.Generate(context.Background(), &AINode{}, nil, nil)
	if !errors.Is(err, ErrBudgetExceeded) {
		t.Errorf("expected ErrBudgetExceeded, got %v", err)
	}
}

func TestMeteredAIExecutorTruncates(t *testing.T) {
	// Truncate returns inner output as success even on overrun.
	inner := &budgetFakeAI{out: "partial", cost: CostEstimate{Tokens: 100}}
	meter := NewMeter(0, 0, 0)
	w := &MeteredAIExecutor{
		Inner:       inner,
		Meter:       meter,
		CurrentNode: &Node{ID: "n", Budget: &Budget{MaxTokens: 10, OnOverrun: "truncate"}},
	}
	out, err := w.Generate(context.Background(), &AINode{}, nil, nil)
	if err != nil {
		t.Errorf("expected nil error, got %v", err)
	}
	if out != "partial" {
		t.Errorf("out = %q, want partial", out)
	}
}

type captureCharges struct{ lines []string }

func (c *captureCharges) WriteCharge(line string) { c.lines = append(c.lines, line) }

func TestRunLimitStopsPaidRetries(t *testing.T) {
	for _, mode := range []string{"fail", "truncate"} {
		inner := &budgetFakeAI{cost: CostEstimate{Dollars: 2}}
		m := NewMeter(0, 1, 0)
		r := NewRunner(&MeteredAIExecutor{Inner: inner, Meter: m})
		wf := &Workflow{Name: "stop", Nodes: []Node{{
			ID: "n", Kind: KindAI, AI: &AINode{Prompt: "paid"},
			Budget: &Budget{MaxDollars: 1, OnOverrun: mode},
			Retry:  &RetryPolicy{MaxAttempts: 3, Backoff: time.Nanosecond},
		}}}
		_, err := r.Run(t.Context(), wf, nil)
		_, spent := m.Totals()
		if !errors.Is(err, ErrBudgetExceeded) || inner.calls != 1 || spent != 2 {
			t.Errorf("%s: calls=%d dollars=%g err=%v", mode, inner.calls, spent, err)
		}
	}
}

func TestRunLimitStopsRetriesAfterPaidFailures(t *testing.T) {
	inner := &budgetFakeAI{err: errors.New("stream broke"), cost: CostEstimate{Dollars: 1}}
	m := NewMeter(0, 2, 0)
	r := NewRunner(&MeteredAIExecutor{Inner: inner, Meter: m})
	r.Budget = m
	wf := &Workflow{Name: "paid-failures", Nodes: []Node{{
		ID: "n", Kind: KindAI, AI: &AINode{Prompt: "paid"},
		Retry: &RetryPolicy{MaxAttempts: 5, Backoff: time.Nanosecond},
	}}}

	report, err := r.Run(t.Context(), wf, nil)
	if !errors.Is(err, ErrBudgetExceeded) || inner.calls != 3 || report.TotalDollars != 3 {
		t.Fatalf("calls=%d dollars=%g err=%v, want 3 calls, $3 and ErrBudgetExceeded", inner.calls, report.TotalDollars, err)
	}
}

func TestFailedCallsStillSpendUpToLimit(t *testing.T) {
	inner := &budgetFakeAI{err: errors.New("stream broke"), cost: CostEstimate{Dollars: 1}}
	m := NewMeter(0, 2, 0)
	mx := MeteredAIExecutor{Inner: inner, Meter: m, CurrentNode: &Node{Budget: &Budget{MaxDollars: 1}}}
	for i := 1; i <= 2; i++ {
		_, err := mx.Generate(t.Context(), &AINode{}, nil, nil)
		if _, spent := m.Totals(); !errors.Is(err, inner.err) || spent != float64(i) {
			t.Fatalf("call %d: spent %g err=%v", i, spent, err)
		}
	}
}

func TestSlogChargeLoggerWritesLine(t *testing.T) {
	c := &captureCharges{}
	logger := &SlogChargeLogger{Writer: c}
	logger.Charge("research", "claude-opus-4-7", CostEstimate{Tokens: 5000, Dollars: 0.075})
	if len(c.lines) != 1 {
		t.Fatalf("lines = %v", c.lines)
	}
	if got := c.lines[0]; got == "" {
		t.Errorf("empty line")
	}
}
