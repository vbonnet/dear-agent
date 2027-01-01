package safegit

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestCredentialResetArgs_ResetsThenSetsGhOnly(t *testing.T) {
	got := CredentialResetArgs("/opt/homebrew/bin/gh")
	want := []string{
		"-c", "credential.helper=",
		"-c", "credential.helper=!/opt/homebrew/bin/gh auth git-credential",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("CredentialResetArgs = %q, want %q", got, want)
	}

	// The empty reset MUST come before the gh helper; otherwise osxkeychain is
	// not cleared from the chain and the hang this package prevents returns.
	emptyIdx := slices.Index(got, "credential.helper=")
	ghIdx := -1
	for i, a := range got {
		if strings.HasPrefix(a, "credential.helper=!") {
			ghIdx = i
		}
	}
	if emptyIdx == -1 || ghIdx == -1 || emptyIdx > ghIdx {
		t.Fatalf("empty reset (idx %d) must precede gh helper (idx %d): %q", emptyIdx, ghIdx, got)
	}
}

func TestForceFlag(t *testing.T) {
	cases := []struct {
		name string
		args []string
		flag string
		want bool
	}{
		{"plain push", []string{"-u", "origin", "main"}, "", false},
		{"short force", []string{"-f", "origin", "main"}, "-f", true},
		{"long force", []string{"--force", "origin", "main"}, "--force", true},
		{"force-with-lease", []string{"--force-with-lease", "origin", "main"}, "--force-with-lease", true},
		{"force-with-lease=ref", []string{"--force-with-lease=main", "origin"}, "--force-with-lease=main", true},
		{"force-if-includes", []string{"--force-if-includes", "origin"}, "--force-if-includes", true},
		// Git's parse-options resolves unambiguous abbreviations of long
		// options, verified against git 2.55.0: `--m` and `--force-w` both
		// parse, while `--zzzz` reports "unknown option". Matching only the
		// spelled-out names left the same hole as the short-cluster bug.
		{"abbrev mirror", []string{"--m", "origin", "main"}, "--m", true},
		{"abbrev mirror longer", []string{"--mirr", "origin", "main"}, "--mirr", true},
		{"abbrev force", []string{"--forc", "origin", "main"}, "--forc", true},
		{"abbrev force-with-lease", []string{"--force-w", "origin", "main"}, "--force-w", true},
		{"abbrev force-if-includes", []string{"--force-if", "origin"}, "--force-if", true},
		{"abbrev force-with-lease with value", []string{"--force-w=main", "origin"}, "--force-w=main", true},
		// --no-force… negations are not prefixes of anything forbidden.
		{"no-force-with-lease stays allowed", []string{"--no-force-with-lease", "origin", "main"}, "", false},
		// Unrelated long options must not be caught by prefix matching.
		{"repo option allowed", []string{"--repo=x", "origin"}, "", false},
		{"porcelain allowed", []string{"--porcelain", "origin", "main"}, "", false},
		{"refspec containing force substring is not a flag", []string{"origin", "feature/force-cleanup"}, "", false},
		{"mirror", []string{"--mirror"}, "--mirror", true},
		{"force refspec +HEAD:main", []string{"origin", "+HEAD:main"}, "+HEAD:main", true},
		{"force refspec wildcard", []string{"origin", "+refs/heads/*:refs/heads/*"}, "+refs/heads/*:refs/heads/*", true},
		{"plain refspec HEAD:main not force", []string{"origin", "HEAD:main"}, "", false},

		// Short-option clusters. git (like POSIX getopt) accepts bundled short
		// options in a single argv token, so `-uf` really is `-u -f` and must be
		// rejected exactly like a standalone `-f`.
		{"cluster -uf forces", []string{"-uf", "origin", "main"}, "-uf", true},
		{"cluster -fu forces", []string{"-fu", "origin", "main"}, "-fu", true},
		{"cluster -vfq forces", []string{"-vfq", "origin", "main"}, "-vfq", true},
		{"cluster -uf with lease-style tail forces", []string{"-qnuf"}, "-qnuf", true},

		// Negative cases: clusters and options with no force in them.
		{"cluster -uv not force", []string{"-uv", "origin", "main"}, "", false},
		{"short upstream not force", []string{"-u", "origin", "main"}, "", false},
		{"short verbose not force", []string{"-v", "origin", "main"}, "", false},
		{"long set-upstream not force", []string{"--set-upstream", "origin", "main"}, "", false},
		{"long follow-tags not force", []string{"--follow-tags", "origin", "main"}, "", false},
		{"no-force is not force", []string{"--no-force", "origin", "main"}, "", false},
		{"push-option value glued with f is not force", []string{"-oforce", "origin", "main"}, "", false},
		{"push-option value separate is not force", []string{"-o", "ci.skip", "origin", "main"}, "", false},

		// End-of-options separator: everything after `--` is a repository or
		// refspec, so a branch literally named `-f` is not a force flag.
		{"dashdash then branch named -f is not force", []string{"origin", "--", "-f"}, "", false},
		{"dashdash then cluster-shaped branch is not force", []string{"--", "origin", "-uf"}, "", false},
		{"force refspec detected after dashdash", []string{"--", "origin", "+main"}, "+main", true},
		{"force flag detected before dashdash", []string{"-uf", "--", "origin", "main"}, "-uf", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			flag, ok := ForceFlag(tc.args)
			if ok != tc.want || flag != tc.flag {
				t.Fatalf("ForceFlag(%q) = (%q, %v), want (%q, %v)", tc.args, flag, ok, tc.flag, tc.want)
			}
		})
	}
}

func TestPushArgs_Structure(t *testing.T) {
	got := PushArgs("/repo", "/gh", []string{"-u", "origin", "main"})
	want := []string{
		"-C", "/repo",
		"-c", "credential.helper=",
		"-c", "credential.helper=!/gh auth git-credential",
		"push", "-u", "origin", "main",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("PushArgs = %q, want %q", got, want)
	}

	// "push" must come after the credential reset, else the reset is parsed as
	// a push argument and ignored.
	pushIdx := slices.Index(got, "push")
	resetIdx := slices.Index(got, "credential.helper=")
	if resetIdx == -1 || pushIdx == -1 || resetIdx > pushIdx {
		t.Fatalf("credential reset (idx %d) must precede push (idx %d): %q", resetIdx, pushIdx, got)
	}
}

func TestPushArgs_NoRepoDirOmitsDashC(t *testing.T) {
	got := PushArgs("", "/gh", []string{"origin", "main"})
	if slices.Contains(got, "-C") {
		t.Fatalf("expected no -C when repoDir empty, got %q", got)
	}
	if got[0] != "-c" {
		t.Fatalf("expected first arg to be credential -c, got %q", got)
	}
}

func TestPush_RejectsForceBeforeRunning(t *testing.T) {
	// The protected destination must be rejected before git push starts.
	err := Push("", []string{"--force", "origin", "main"}, time.Second)
	if err == nil || !strings.Contains(err.Error(), "protected/default") {
		t.Fatalf("expected force rejection, got %v", err)
	}
}

func TestForcePushViolation_AllowsFeatureBranches(t *testing.T) {
	// A repository with a resolvable origin/HEAD. Passing "" would use the
	// ambient working directory, and an actions/checkout clone has no
	// refs/remotes/origin/HEAD, so the default-branch check fails closed and
	// the test would be measuring the checkout rather than the policy.
	repo := newPolicyRepo(t)
	cases := []struct {
		name string
		args []string
	}{
		{"force-with-lease branch", []string{"--force-with-lease", "origin", "feature/rebased"}},
		{"short force branch", []string{"-f", "origin", "fix/stale-pr"}},
		{"force refspec to feature", []string{"origin", "+HEAD:refs/heads/feature/rebased"}},
		{"force refspec after separator to feature", []string{"--", "origin", "+HEAD:refs/heads/feature/rebased"}},
		{"implicit current feature", []string{"--force-with-lease", "origin"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if target, blocked := ForcePushViolation(repo, "feature/current", tc.args); blocked {
				t.Fatalf("ForcePushViolation(%q) blocked %q", tc.args, target)
			}
		})
	}
}

func TestForcePushViolation_BlocksProtectedBranches(t *testing.T) {
	repo := newPolicyRepo(t)
	cases := []struct {
		name string
		args []string
	}{
		{"force main", []string{"--force", "origin", "main"}},
		{"force master", []string{"--force-with-lease", "origin", "master"}},
		{"force lease equals main", []string{"--force-with-lease=main", "origin"}},
		{"force refspec to main", []string{"origin", "+HEAD:refs/heads/main"}},
		{"force refspec after separator to main", []string{"--", "origin", "+HEAD:refs/heads/main"}},
		{"mirror", []string{"--mirror"}},
		{"implicit current main", []string{"--force-with-lease", "origin"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			current := "feature/current"
			if tc.name == "implicit current main" {
				current = "main"
			}
			if _, blocked := ForcePushViolation(repo, current, tc.args); !blocked {
				t.Fatalf("ForcePushViolation(%q) allowed protected force-push", tc.args)
			}
		})
	}
}

// TestForceFlag_AbbreviatedLongOptionWithValue pins the behaviour an
// abbreviation carrying its optional value depends on: git accepts
// `--force-with-l=main`, and matching the whole token against the full option
// name would never match because of the `=main` suffix.
func TestForceFlag_AbbreviatedLongOptionWithValue(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		args []string
		want bool
	}{
		{"abbreviated lease with value", []string{"--force-with-l=main", "origin", "topic"}, true},
		{"abbreviated lease bare", []string{"--force-with-l", "origin", "topic"}, true},
		{"full lease with value", []string{"--force-with-lease=main", "origin", "topic"}, true},
		{"abbreviated force", []string{"--forc", "origin", "topic"}, true},
		{"abbreviated mirror", []string{"--mirr", "origin"}, true},
		{"abbreviated if-includes with value", []string{"--force-if-inc=x", "origin"}, true},
		{"unrelated option with value", []string{"--repo=origin", "origin", "topic"}, false},
		{"negated force", []string{"--no-force-with-lease", "origin", "topic"}, false},
		{"plain push", []string{"origin", "topic"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			flag, got := ForceFlag(tc.args)
			if got != tc.want {
				t.Fatalf("ForceFlag(%v) = (%q, %v), want %v", tc.args, flag, got, tc.want)
			}
		})
	}
}
