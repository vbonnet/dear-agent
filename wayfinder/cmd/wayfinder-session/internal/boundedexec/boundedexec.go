// Package boundedexec runs the external commands that Wayfinder gates shell
// out to, under a wall-clock bound that actually holds.
//
// It exists because a context deadline is not by itself a bound.
// exec.CommandContext signals only the direct child; a descendant that
// inherited the output pipes keeps the write end open, so Cmd.Wait blocks
// until that descendant exits. A `go test ./...` run leaves reparented test
// binaries behind, which is how a documented ten-minute gate timeout turned
// into an indefinite hang in `wayfinder session complete-phase`.
//
// Every command run through this package is bounded, detached from stdin, and
// reports progress while it runs. A gate may be slow; it may never be silent.
package boundedexec

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	// DefaultWaitDelay bounds how long a killed command may keep the output
	// pipes open before Wait gives up on them. This is what converts a
	// deadline into a real bound.
	DefaultWaitDelay = 5 * time.Second

	// DefaultHeartbeat is how often a still-running command reports that it is
	// alive, so an operator never watches a blank terminal.
	DefaultHeartbeat = 30 * time.Second

	// MaxOutputBytes bounds what a single command may buffer, so a noisy build
	// or test run cannot exhaust the caller. Half of it keeps the start of the
	// output and half keeps the end, because the end is where toolchains print
	// the summary a gate reads.
	MaxOutputBytes = 8 << 20

	// progressQueue bounds how many progress lines may be in flight. A gate
	// emits a handful, so exceeding this means the writer is not draining.
	progressQueue = 64

	// progressDrainGrace bounds how long Run waits for queued progress lines to
	// reach the writer before returning without them.
	progressDrainGrace = 2 * time.Second
)

// Command describes one bounded external command.
type Command struct {
	Dir     string        // working directory
	Label   string        // human-readable name for progress lines, e.g. "Gate 9 build"
	Name    string        // executable
	Args    []string      // arguments, excluding argv[0]
	Timeout time.Duration // wall-clock bound; zero means no deadline
	Env     []string      // "KEY=value" settings that override the inherited environment
	// ReplaceEnv, when non-nil, is the command's whole environment instead:
	// nothing is inherited and Env is ignored. An empty, non-nil slice runs
	// the command with no environment at all. Callers use it to keep
	// credentials and settings from a child that must not see them.
	ReplaceEnv []string
	// Input, when non-empty, is the command's whole standard input, read
	// from memory. Standard input is otherwise detached, so a command never
	// waits on a terminal either way.
	Input string
	// Context, when non-nil, also bounds the command: once it is cancelled or
	// its deadline passes, the whole process group is killed, as on a
	// timeout. Result.Err then wraps the context's error. A context that is
	// already done starts nothing. One that ends after the command exited
	// but before Run returns still sets Result.Err, even over a clean exit:
	// a caller that gave up never receives a run it can take as complete.
	Context context.Context

	// WaitDelay, Heartbeat and Progress are overridable for tests; zero values
	// select the package defaults, and a nil Progress writes to stderr.
	WaitDelay time.Duration
	Heartbeat time.Duration
	Progress  io.Writer

	// Quiet suppresses the start, success and failure lines for short probes,
	// such as Git status checks, whose callers report their own outcome and
	// which would otherwise flood the progress output. Heartbeats and timeouts
	// are still reported, so a stalled probe is never silent.
	Quiet bool

	// SplitStderr captures stderr in Result.Stderr instead of mixing it into
	// Result.Output. It is for commands whose stdout is parsed, where a warning
	// from a command that succeeded would otherwise read as data. Gates that
	// quote their output leave it off, which keeps the two streams in order.
	SplitStderr bool
}

// Result is the outcome of one Command.
type Result struct {
	Output   string        // combined stdout and stderr; beyond MaxOutputBytes the middle is dropped
	Stderr   string        // stderr alone, under the same limit; empty unless SplitStderr moved it out of Output
	Elapsed  time.Duration // how long the command actually ran
	TimedOut bool          // the wall-clock bound expired
	// Truncated reports that the middle of Output was dropped to stay within
	// MaxOutputBytes. Callers that parse Output as a complete inventory, rather
	// than quote it to an operator, must not trust it when this is set.
	Truncated bool
	Err       error // non-nil if the command failed, was killed, or could not start
}

// Run executes the command. It always returns: either the command finished, or
// the deadline expired and WaitDelay released the wait.
func (c Command) Run() Result {
	// A caller that is already done gets no command at all: AfterFunc below
	// cancels asynchronously, so without this check a cancelled caller could
	// still see the command start.
	if c.Context != nil {
		if err := c.Context.Err(); err != nil {
			return Result{Err: fmt.Errorf("%s not started: %w", c.Label, err)}
		}
	}
	progress := c.Progress
	if progress == nil {
		progress = os.Stderr
	}
	heartbeat := c.Heartbeat
	if heartbeat <= 0 {
		heartbeat = DefaultHeartbeat
	}
	waitDelay := c.WaitDelay
	if waitDelay <= 0 {
		waitDelay = DefaultWaitDelay
	}

	// Setpgid takes the command out of Wayfinder's foreground process group, so
	// a terminal Ctrl-C no longer reaches it. Without this, interrupting a gate
	// would kill Wayfinder and leave the build or test running orphaned. Making
	// the context signal-aware routes the interrupt back through Cancel, which
	// kills the whole group.
	sigCtx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	ctx := sigCtx
	// NotifyContext reports that a signal arrived but not which one, and the
	// difference is visible to whoever supervises Wayfinder: SIGTERM must not
	// come back as SIGINT. A second registration on the same signals records it.
	arrived := make(chan os.Signal, 1)
	signal.Notify(arrived, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(arrived)
	cancel := context.CancelFunc(func() {})
	if c.Timeout > 0 {
		ctx, cancel = context.WithTimeout(ctx, c.Timeout)
	}
	defer cancel()
	if c.Context != nil {
		// The caller's context joins the signal and timeout bound rather
		// than replacing it, so an interrupt still ends the whole group.
		var cancelCaller context.CancelFunc
		ctx, cancelCaller = context.WithCancel(ctx)
		defer cancelCaller()
		stop := context.AfterFunc(c.Context, cancelCaller)
		defer stop()
	}

	// Callers pass fixed per-language command tables, never user input.
	cmd := exec.CommandContext(ctx, c.Name, c.Args...)
	cmd.Dir = c.Dir
	if c.ReplaceEnv != nil {
		cmd.Env = c.ReplaceEnv
	} else {
		cmd.Env = append(cmd.Environ(), c.Env...)
	}
	// Explicitly detach stdin. A gate must never block waiting on a terminal
	// that a non-interactive host session does not have.
	cmd.Stdin = nil
	if c.Input != "" {
		cmd.Stdin = strings.NewReader(c.Input)
	}
	// Kill the whole process group on cancellation, not just the launcher we
	// started, so descendants do not outlive the gate that gave up on them.
	configureProcessGroup(cmd)
	// cancelled records that cancellation actually reached the process. Without
	// it, an ordinary non-zero exit that happens to land next to an expiring
	// deadline reads as a timeout, and the gate then advises raising the
	// timeout instead of showing the real build or test failure.
	var cancelled atomic.Bool
	cmd.Cancel = func() error {
		err := killProcessTree(cmd)
		// Only a kill that actually reached a live process counts. A process
		// that had already exited reports ErrProcessDone, and treating that as
		// proof of cancellation relabels an ordinary failure as a timeout on
		// platforms where the process state cannot tell the two apart.
		if err == nil {
			cancelled.Store(true)
		}
		return err
	}
	// Release Wait once the child is killed, even if a descendant still holds
	// the pipes. This is the difference between a bounded gate and a hang.
	cmd.WaitDelay = waitDelay

	out := &cappedWriter{limit: MaxOutputBytes}
	errOut := out
	if c.SplitStderr {
		errOut = &cappedWriter{limit: MaxOutputBytes}
	}
	cmd.Stdout = out
	cmd.Stderr = errOut

	sink := newProgressSink(progress)
	defer sink.close()

	if !c.Quiet {
		sink.emit("▶  %s: running `%s`%s\n", c.Label, c.commandLine(), c.timeoutSuffix())
	}

	start := time.Now()
	done := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		// A panic here must not take the gate down: this package exists to make
		// a gate bounded, and trading an indefinite wait for a crash is no fix.
		defer func() {
			if r := recover(); r != nil {
				sink.emit("!  %s: progress reporting stopped after a panic: %v\n", c.Label, r)
			}
		}()
		c.beat(done, sink, start, heartbeat)
	}()

	err := cmd.Run()
	// Joining the heartbeat is safe because the sink never blocks on the
	// caller's writer; a wedged writer costs dropped lines, never a stuck join.
	close(done)
	<-stopped
	elapsed := time.Since(start)

	timedOut, err := classifyOutcome(cmd.ProcessState, err, cancelled.Load(), ctx.Err())

	switch {
	case timedOut:
		sink.emit("⏱  %s: timed out after %s\n", c.Label, c.Timeout)
	case err == nil:
		if !c.Quiet {
			sink.emit("✓  %s: completed in %s\n", c.Label, elapsed.Round(time.Second))
		}
	case !c.Quiet:
		sink.emit("✗  %s: failed after %s\n", c.Label, elapsed.Round(time.Second))
	}

	// An interrupt must end Wayfinder, not just this command. Consuming the
	// signal here and returning would let complete-phase treat the cancelled
	// review as an abstention and carry on to complete the phase, which is the
	// opposite of what the operator asked for. Restore the default disposition
	// and re-raise the signal that actually arrived.
	//
	// The order matters. The progress drain can take up to progressDrainGrace
	// against a wedged writer, and a signal that lands then is consumed by the
	// still-registered handlers, so the drain happens first and the handlers are
	// removed before the decision. signal.Stop guarantees that a signal delivered
	// before it returns is already in arrived, and one delivered after it takes
	// the default action, so no interrupt can fall between the two.
	//
	// The signal-only context is checked rather than the combined one: when the
	// deadline expires first and the interrupt lands while Wait is still draining
	// the pipes, the combined context reports DeadlineExceeded and would hide it.
	// It is read before stopSignals, which cancels it.
	//
	// re-raising is not assumed to be fatal: reraise falls back to exiting with
	// the signal's status when the signal was inherited as ignored.
	sink.close()
	interrupted := sigCtx.Err() != nil
	stopSignals()
	signal.Stop(arrived)
	endIfInterrupted(cmd, arrived, interrupted)

	if c.Context != nil && c.Context.Err() != nil && !timedOut {
		err = fmt.Errorf("%s stopped: %w", c.Label, c.Context.Err())
	}
	result := Result{Output: out.String(), Elapsed: elapsed, TimedOut: timedOut, Truncated: out.dropped > 0, Err: err}
	if c.SplitStderr {
		result.Stderr = errOut.String()
	}
	return result
}

// endIfInterrupted ends Wayfinder with the signal that arrived, if one did,
// and returns otherwise.
//
// os/exec stops watching the context once it has reaped the launcher, so an
// interrupt that lands while a backgrounded worker still holds the pipes never
// reaches Cancel. What is left of the group is killed here, before Wayfinder
// itself goes.
func endIfInterrupted(cmd *exec.Cmd, arrived <-chan os.Signal, interrupted bool) {
	sig, pending := pendingSignal(arrived)
	if !pending && !interrupted {
		return
	}
	terminateGroup(cmd)
	if pending {
		reraise(sig)
	}
	reraise(os.Interrupt)
}

// EndWithSignal ends Wayfinder as the signal sig would have. It is for a gate
// that caught sig itself, to clean up before it goes, and it never returns.
func EndWithSignal(sig os.Signal) { reraise(sig) }

// pendingSignal reports a signal that the handlers caught and nobody has acted
// on yet.
func pendingSignal(arrived <-chan os.Signal) (os.Signal, bool) {
	select {
	case sig := <-arrived:
		return sig, true
	default:
		return nil, false
	}
}

// progressSink serializes progress lines onto the caller's writer from a single
// goroutine and never lets that writer delay the command.
//
// A caller's writer can block indefinitely: Wayfinder's stderr redirected into
// a full, undrained pipe is enough. Writing progress inline would then hold the
// gate open through the very code added to keep it bounded, so lines are queued
// and dropped rather than waited on.
type progressSink struct {
	lines    chan string
	done     chan struct{}
	closeOne sync.Once
}

func newProgressSink(w io.Writer) *progressSink {
	s := &progressSink{lines: make(chan string, progressQueue), done: make(chan struct{})}
	go func() {
		defer close(s.done)
		// The writer belongs to the caller. If it panics, drop the rest rather
		// than take the process down.
		defer func() {
			if r := recover(); r != nil {
				fmt.Fprintf(os.Stderr, "boundedexec: progress writer panicked: %v\n", r)
			}
		}()
		for line := range s.lines {
			fmt.Fprint(w, line)
		}
	}()
	return s
}

// emit queues a line, or drops it when the writer is not keeping up. Dropping
// is deliberate: a progress line is never worth blocking a gate on.
func (s *progressSink) emit(format string, args ...any) {
	select {
	case s.lines <- fmt.Sprintf(format, args...):
	default:
	}
}

// close stops the sink and waits a bounded time for queued lines to land. A
// wedged writer simply loses the tail.
// close is idempotent: the interrupt path closes the sink before re-raising,
// and Run's deferred close still runs afterwards.
func (s *progressSink) close() {
	s.closeOne.Do(func() {
		close(s.lines)
		select {
		case <-s.done:
		case <-time.After(progressDrainGrace):
		}
	})
}

// classifyOutcome recovers the command's real outcome and decides whether the
// deadline is what ended it.
//
// os/exec can replace a finished command's result with the context error: when
// cancellation races the exit, Cancel returns nil for a process that is already
// dead (killing its zombie group succeeds), and Wait then prefers ctx.Err() to
// the real status. So the returned error cannot be trusted to describe how the
// process ended. A recorded ProcessState reporting a normal exit can: a
// successful build stays successful, and a real failure keeps its exit code and
// its diagnostic instead of being relabelled a timeout.
func classifyOutcome(state *os.ProcessState, err error, cancelled bool, ctxErr error) (timedOut bool, outcome error) {
	// A launcher can exit cleanly while a descendant still holds the output
	// pipes, and Wait then gives up after WaitDelay. The command's own status
	// says success, but the gate never received its output and the descendant is
	// still running, so this must not be laundered into a pass.
	//
	// The process group is deliberately not killed here: Wait has already reaped
	// the child, so its PID no longer reliably names that group and could name
	// somebody else's.
	if errors.Is(err, exec.ErrWaitDelay) {
		return false, err
	}
	if state != nil && !endedByCancellation(state, cancelled) {
		if state.Success() {
			return false, nil
		}
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			return false, exitErr
		}
		return false, &exec.ExitError{ProcessState: state}
	}
	// No normal exit: the process was signalled, never started, or Wait gave up
	// on descendants holding the pipes. Only now can the deadline own the result.
	return err != nil && cancelled && errors.Is(ctxErr, context.DeadlineExceeded), err
}

// beat writes a liveness line every interval until done is closed, so a gate
// that legitimately takes minutes still shows that it is making progress.
func (c Command) beat(done <-chan struct{}, sink *progressSink, start time.Time, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-done:
			return
		case <-ticker.C:
			sink.emit("⏳ %s: still running (%s elapsed%s)\n",
				c.Label, time.Since(start).Round(time.Second), c.timeoutRemainder())
		}
	}
}

// CommandLine renders the command the way an operator would retype it.
func (c Command) CommandLine() string { return c.commandLine() }

func (c Command) commandLine() string {
	return strings.TrimSpace(c.Name + " " + strings.Join(c.Args, " "))
}

func (c Command) timeoutSuffix() string {
	if c.Timeout <= 0 {
		return ""
	}
	return fmt.Sprintf(" (timeout %s)", c.Timeout)
}

func (c Command) timeoutRemainder() string {
	if c.Timeout <= 0 {
		return ""
	}
	return fmt.Sprintf(", timeout %s", c.Timeout)
}

// ExitCode reports the child's exit status, or -1 when it never exited
// normally (killed by the deadline, or failed to start).
func (r Result) ExitCode() int {
	if exitErr, ok := errors.AsType[*exec.ExitError](r.Err); ok {
		return exitErr.ExitCode()
	}
	if r.Err != nil {
		return -1
	}
	return 0
}

// cappedWriter keeps the first and the last limit/2 bytes of the output and
// drops the middle, reporting how much it dropped. Gate commands can be very
// noisy, and the end of the output is where toolchains print the per-test
// results and summaries that gates parse, so keeping only a prefix would turn
// a long but successful run into "no tests found".
type cappedWriter struct {
	head    bytes.Buffer
	tail    []byte // ring buffer of the most recent bytes once head is full
	next    int    // next write position in tail once it has wrapped
	wrapped bool
	dropped int64
	limit   int
}

func (w *cappedWriter) Write(p []byte) (int, error) {
	n := len(p)
	headLimit := w.limit - w.limit/2
	if room := headLimit - w.head.Len(); room > 0 {
		take := min(room, len(p))
		w.head.Write(p[:take])
		p = p[take:]
	}
	tailLimit := w.limit / 2
	if tailLimit <= 0 {
		w.dropped += int64(len(p))
		return n, nil
	}
	for len(p) > 0 {
		if !w.wrapped {
			take := min(tailLimit-len(w.tail), len(p))
			w.tail = append(w.tail, p[:take]...)
			p = p[take:]
			if len(w.tail) == tailLimit {
				w.wrapped = true
				w.next = 0
			}
			continue
		}
		take := min(tailLimit-w.next, len(p))
		w.dropped += int64(take)
		copy(w.tail[w.next:], p[:take])
		w.next = (w.next + take) % tailLimit
		p = p[take:]
	}
	return n, nil
}

func (w *cappedWriter) String() string {
	tail := w.tail
	if w.wrapped {
		tail = append(append([]byte{}, w.tail[w.next:]...), w.tail[:w.next]...)
	}
	if w.dropped == 0 {
		return w.head.String() + string(tail)
	}
	return w.head.String() +
		fmt.Sprintf("\n[output truncated: %d bytes omitted; limit %d bytes]\n", w.dropped, w.limit) +
		string(tail)
}
