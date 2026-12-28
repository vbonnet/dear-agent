package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vbonnet/dear-agent/pkg/llm/quota"
)

func TestQuotaPublication(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "latest.json")
	bin := filepath.Join(dir, "codexbar")
	t.Setenv("QUOTA_FIXTURE", filepath.Join(dir, "dashboard"))
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nif [ \"$1\" = dashboard ]; then cat \"$QUOTA_FIXTURE\"; else echo '[]'; fi\n"), 0700); err != nil {
		t.Fatal(err)
	}
	cmd, _, err := rootCmd.Find([]string{"quota-meter"})
	if err != nil || cmd.Name() != "quota-meter" {
		t.Fatalf("missing publisher: %v", err)
	}
	cmd = newQuotaMeterCommand()
	cmd.SetContext(t.Context())
	run := func(refresh bool, want string) {
		t.Helper()
		if err := cmd.ParseFlags([]string{"--state-file", path, "--command", bin, fmt.Sprintf("--refresh=%t", refresh)}); err != nil {
			t.Fatal(err)
		}
		err := cmd.RunE(cmd, nil)
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Fatalf("want error containing %q, got %v", want, err)
		}
	}
	now := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	write := func(at time.Time, providers string) {
		t.Helper()
		data := fmt.Sprintf(`{"schemaVersion":1,"host":{"codexBarVersion":"0.49.2"},"generatedAt":%q,"providers":[%s]}`, at.Format(time.RFC3339), providers)
		if err := os.WriteFile(os.Getenv("QUOTA_FIXTURE"), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const empty = `{"id":"claude","windows":[{"label":"week","remainingPercent":0}]}`
	const full = `{"id":"claude","windows":[{"label":"week","remainingPercent":99}]}`
	run(false, "missing")
	write(now, empty)
	run(true, "")
	for _, tc := range []struct{ family, want string }{{"anthropic", "exhausted"}, {"openai", "missing"}} {
		probe := newQuotaMeterCommand()
		probe.SetContext(t.Context())
		if err := probe.ParseFlags([]string{"--state-file", path, "--json", "--check", "--family", tc.family}); err != nil {
			t.Fatal(err)
		}
		if err := probe.RunE(probe, nil); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", tc.family, err)
		}
	}
	write(now.Add(-time.Minute), full)
	run(true, "older")
	write(now.Add(-time.Hour), full)
	run(true, "stale")
	write(now.Add(time.Second), "")
	run(true, "missing")
	write(now.Add(time.Second), `{"id":"claude","updatedAt":"2000-01-01T00:00:00Z","windows":[{"remainingPercent":50}]}`)
	run(true, "stale")
	s, err := quota.ReadStateFile(path)
	if err != nil {
		t.Fatal(err)
	}
	p, ok := s.Provider("anthropic")
	if !ok || p.BreakerState != "open" || !s.GeneratedAt.Equal(now) {
		t.Fatalf("lost newer exhaustion: %+v", s)
	}
	s.GeneratedAt = now.Add(-time.Hour)
	if err := quota.WriteStateFile(path, s); err != nil {
		t.Fatal(err)
	}
	run(false, "stale")
}

func TestConcurrentQuotaPublication(t *testing.T) {
	path := filepath.Join(t.TempDir(), "quota", "latest.json")
	now := time.Now().UTC().Add(-time.Minute)
	start := make(chan struct{})
	done := make(chan error, 12)
	for i := range cap(done) {
		go func() {
			<-start
			done <- publishQuotaReading(path, &quota.State{
				Version: quota.StateFileVersion, GeneratedAt: now.Add(-time.Duration(i) * time.Second),
				Providers: []quota.ProviderState{{Family: "openai", Readable: true, RoutingClass: "healthy", BreakerState: "closed"}},
			})
		}()
	}
	close(start)
	for range cap(done) {
		if err := <-done; err != nil && !strings.Contains(err.Error(), "older") {
			t.Error(err)
		}
	}
	got, err := quota.ReadStateFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !got.GeneratedAt.Equal(now) {
		t.Fatalf("latest %v, want %v", got.GeneratedAt, now)
	}
}

func TestQuotaProviderCannotRegressInsideNewDashboard(t *testing.T) {
	path := filepath.Join(t.TempDir(), "quota.json")
	now := time.Now().UTC().Add(-time.Minute)
	write := func(dashboard, provider time.Time, breaker string) error {
		return publishQuotaReading(path, &quota.State{
			Version: quota.StateFileVersion, GeneratedAt: dashboard,
			Providers: []quota.ProviderState{{
				Family: "anthropic", Readable: true, RoutingClass: "avoid",
				UpdatedAt: provider, BreakerState: breaker,
			}},
		})
	}
	if err := write(now, now, "open"); err != nil {
		t.Fatal(err)
	}
	for _, older := range []time.Time{now.Add(-time.Minute), {}, now} {
		if err := write(now.Add(time.Second), older, "closed"); err == nil {
			t.Fatalf("accepted older or unconfirmed recovery %v", older)
		}
	}
	if err := write(now.Add(time.Second), now.Add(time.Second), "closed"); err != nil {
		t.Fatal(err)
	}
}
