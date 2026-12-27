package ui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCleanupConfirmationDescription_ListsEachSelectedTarget(t *testing.T) {
	archive := []string{`"shared-name" [ID: "stopped-id"]`}
	remove := []string{
		`"shared-name" [ID: "archive-a"]`,
		`"shared-name" [ID: "archive-b"]`,
	}
	want := "Archive 1 session:\n" +
		"  - \"shared-name\" [ID: \"stopped-id\"]\n" +
		"Delete 2 sessions:\n" +
		"  - \"shared-name\" [ID: \"archive-a\"]\n" +
		"  - \"shared-name\" [ID: \"archive-b\"]\n" +
		"\nThis action cannot be undone for deleted sessions."
	if got := cleanupConfirmationDescription(archive, remove); got != want {
		t.Errorf("confirmation description = %q, want %q", got, want)
	}
}

func TestConfirmCleanup_LongListRemainsVisibleAndNoRejects(t *testing.T) {
	var out bytes.Buffer
	targets := make([]string, 40)
	for i := range targets {
		targets[i] = fmt.Sprintf("selected-%02d [ID: %02d]", i, i)
	}
	confirmed, err := confirmCleanupWithIO(context.Background(), nil, targets, DefaultConfig(), &out, strings.NewReader("\r"))
	if err != nil || confirmed {
		t.Fatalf("confirmation = %v, err = %v, want rejected", confirmed, err)
	}
	for _, fragment := range []string{targets[0], targets[len(targets)-1], "cannot be undone"} {
		if !strings.Contains(out.String(), fragment) {
			t.Errorf("confirmation output missing %q", fragment)
		}
	}
}

func TestConfirmCleanup_ListsTargetsBeforeAccepting(t *testing.T) {
	var out bytes.Buffer
	archive := []string{`"shared-name" [ID: "stopped-id"]`}
	remove := []string{`"shared-name" [ID: "archive-b"]`}
	confirmed, err := confirmCleanupWithIO(context.Background(), archive, remove, DefaultConfig(), &out, strings.NewReader("y"))
	if err != nil || !confirmed {
		t.Fatalf("confirmation = %v, err = %v, want accepted", confirmed, err)
	}
	for _, fragment := range []string{archive[0], remove[0], "cannot be undone", "Confirm cleanup"} {
		if !strings.Contains(out.String(), fragment) {
			t.Errorf("confirmation output missing %q: %q", fragment, out.String())
		}
	}
}

func TestConfirmCleanup_OutputFailureCannotConfirm(t *testing.T) {
	confirmed, err := confirmCleanupWithIO(context.Background(), []string{"target"}, nil, DefaultConfig(), failingCleanupWriter{}, strings.NewReader("y"))
	if err == nil || confirmed {
		t.Fatalf("confirmation = %v, err = %v, want display failure", confirmed, err)
	}
}

func TestConfirmCleanup_RemainsVisibleWhenStdoutRedirected(t *testing.T) {
	if os.Getenv("AGM_TEST_CONFIRM_STDERR_HELPER") == "1" {
		confirmed, err := ConfirmCleanup(context.Background(), nil, []string{`"shared-name" [ID: "archive-b"]`}, DefaultConfig())
		if err != nil || confirmed {
			t.Fatalf("confirmation = %v, err = %v, want rejected", confirmed, err)
		}
		return
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestConfirmCleanup_RemainsVisibleWhenStdoutRedirected$")
	cmd.Env = []string{
		"AGM_TEST_CONFIRM_STDERR_HELPER=1",
		"HOME=" + t.TempDir(),
		"TERM=dumb",
	}
	cmd.Stdin = strings.NewReader("n")
	cmd.Stdout = io.Discard
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("redirected confirmation failed: %v; stderr = %q", err, stderr.String())
	}
	for _, fragment := range []string{`[ID: "archive-b"]`, "cannot be undone", "Confirm cleanup"} {
		if !strings.Contains(stderr.String(), fragment) {
			t.Errorf("redirected confirmation missing %q: %q", fragment, stderr.String())
		}
	}
}

func TestConfirmCleanup_CancellationUnblocksOpenInput(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close(); _ = w.Close() })
	out := &cleanupPromptSignal{seen: make(chan struct{})}
	done := make(chan error, 1)
	go func() {
		confirmed, err := confirmCleanupWithIO(ctx, []string{"target"}, nil, DefaultConfig(), out, r)
		if confirmed {
			err = fmt.Errorf("canceled cleanup confirmed")
		}
		done <- err
	}()
	select {
	case <-out.seen:
	case err := <-done:
		t.Fatalf("confirmation ended before prompt appeared: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("cleanup prompt did not appear")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("confirmation returned %v, want context cancellation", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("cleanup prompt blocked after cancellation")
	}
}

type cleanupPromptSignal struct {
	seen chan struct{}
	once sync.Once
}

func (w *cleanupPromptSignal) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte("Yes, proceed")) {
		w.once.Do(func() { close(w.seen) })
	}
	return len(p), nil
}

type failingCleanupWriter struct{}

func (failingCleanupWriter) Write([]byte) (int, error) { return 0, errors.New("output failed") }
