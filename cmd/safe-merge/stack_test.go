package main

import (
	"context"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/internal/safegit"
)

// SAFE-MERGE-12: only --stack asks for the pull requests below.
func TestRunStackFlag(t *testing.T) {
	original := safeMerge
	t.Cleanup(func() { safeMerge = original })
	var got safegit.MergeConfig
	safeMerge = func(_ context.Context, cfg safegit.MergeConfig) error {
		got = cfg
		return nil
	}
	for _, args := range [][]string{nil, {"--stack"}} {
		if err := run(append([]string{"--pr", "7", "--repo", "o/r"}, args...)); err != nil {
			t.Fatal(err)
		}
		if want := len(args) == 1; got.Stack != want || got.PRNumber != 7 || got.Repo != "o/r" {
			t.Errorf("args %q give %+v, want Stack=%t", args, got, want)
		}
	}
	if !strings.Contains(usage, "--stack") {
		t.Error("the usage text must document --stack")
	}
}
