package main

import (
	"strings"
	"testing"
)

func TestRun_Errors(t *testing.T) {
	cases := []struct {
		name    string
		argv    []string
		wantErr string
	}{
		{"missing -C value", []string{"-C"}, "-C requires"},
		{"missing --base value", []string{"--base"}, "--base requires"},
		{"missing --timeout value", []string{"--timeout"}, "--timeout requires"},
		{"bad timeout", []string{"--timeout", "soon"}, "invalid --timeout"},
		{"unknown flag", []string{"--bogus"}, "unknown flag"},
		{"missing --pr value", []string{"--pr"}, "--pr requires"},
		{"bad --pr", []string{"--pr", "x", "--repo", "o/r"}, "invalid --pr"},
		{"zero --pr", []string{"--pr", "0", "--repo", "o/r"}, "invalid --pr"},
		{"missing --repo value", []string{"--pr", "3", "--repo"}, "--repo requires"},
		{"--pr without --repo", []string{"--pr", "3"}, "given together"},
		{"--repo without --pr", []string{"--repo", "o/r"}, "given together"},
		{"--pr with --base", []string{"--pr", "3", "--repo", "o/r", "--base", "dev"}, "does not apply with --pr"},
		{"--pr with --auto", []string{"--pr", "3", "--repo", "o/r", "--auto"}, "does not apply with --pr"},
		{"--pr with -C", []string{"-C", "/tmp", "--pr", "3", "--repo", "o/r"}, "does not apply with --pr"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := run(tc.argv)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("run(%v) = %v, want substring %q", tc.argv, err, tc.wantErr)
			}
		})
	}
}

func TestRun_HelpIsNotAnError(t *testing.T) {
	for _, argv := range [][]string{{"--help"}, {"-h"}} {
		if err := run(argv); err != nil {
			t.Errorf("run(%v) = %v, want nil (help text)", argv, err)
		}
	}
}

// SAFE-REBASE-06: mergeloop's invocation contract parses as PR mode.
func TestParse_MergeloopInvocationIsPRMode(t *testing.T) {
	args, help, err := parseRebaseArgs([]string{"--pr", "42", "--repo", "vbonnet/dear-agent"})
	if err != nil || help {
		t.Fatalf("parse = %v, help=%v", err, help)
	}
	if !args.prMode() || args.pr != 42 || args.repo != "vbonnet/dear-agent" {
		t.Fatalf("args = %+v, want PR mode for #42", args)
	}
}
