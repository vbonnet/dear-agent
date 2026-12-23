package fsguard

import (
	"reflect"
	"strings"
	"testing"
)

// Pushes hidden behind shell syntax must still be found, with the arguments git
// push itself receives.
func TestScanPushesSeesThroughShellForms(t *testing.T) {
	g := pushScanGuard()
	want := []string{"-f", "origin", "main"}
	for _, cmd := range []string{
		"git -c push.default=current push -f origin main",
		"git -c color.ui=never --no-pager push -f origin main",
		"bash -c 'git push -f origin main'",
		"bash -lc 'git push -f origin main'",
		"sh -o errexit -c 'git push -f origin main'",
		"eval git push -f origin main",
		"! git push -f origin main",
		"if true; then git push -f origin main; fi",
		"while false; do git push -f origin main; done",
	} {
		got, ok := g.ScanPushes(cmd, "/w/repo")
		if !ok {
			t.Errorf("%q: not parseable", cmd)
			continue
		}
		if len(got) != 1 || !reflect.DeepEqual(got[0].Args, want) {
			t.Errorf("%q: got %+v, want one push with Args %q", cmd, got, want)
		}
	}
}

// A shell script the scanner cannot parse makes the outer command unparseable;
// it must not read as a command with no push in it.
func TestScanPushesNestedUnparseableIsUnparseable(t *testing.T) {
	g := pushScanGuard()
	if _, ok := g.ScanPushes(`bash -c 'git push -f origin "main'`, "/w/repo"); ok {
		t.Error("nested unterminated quote reported as parseable")
	}
}

// Destinations Bash or git decide at run time are flagged, so the caller can
// refuse a force-push it cannot actually judge; literal ones are not.
func TestScanPushesFlagsRunTimeDestinations(t *testing.T) {
	g := pushScanGuard()
	unresolved := map[string]string{
		`git push -f origin "$branch"`:                         "shell expansion",
		"git push -f origin `echo main`":                       "shell expansion",
		"git push -f origin $(echo main)":                      "shell expansion",
		`git -C "$REPO" push -f origin feature/x`:              "repository directory",
		"git -c remote.origin.push=+HEAD:main push -f origin":  "configuration override",
		"git -c Push.Default=current push -f origin":           "configuration override",
		"git --config-env=url.x.pushInsteadOf=V push -f o b":   "configuration override",
		"git --git-dir=/elsewhere/.git push -f origin feature": "repository override",
		"GIT_DIR=/elsewhere/.git git push -f origin feature":   "environment override",
		"env GIT_CONFIG_COUNT=1 git push -f origin feature":    "environment override",
	}
	for cmd, wantWord := range unresolved {
		got, ok := g.ScanPushes(cmd, "/w/repo")
		if !ok || len(got) != 1 {
			t.Errorf("%q: ok=%v got %+v, want one push", cmd, ok, got)
			continue
		}
		if !strings.Contains(got[0].Unresolved, wantWord) {
			t.Errorf("%q: Unresolved = %q, want it to mention %q", cmd, got[0].Unresolved, wantWord)
		}
	}
	for _, cmd := range []string{
		"git push -f origin feature/x",
		"git -c user.name=x push -f origin feature/x",
		"git -C $HOME/w/repo push -f origin feature/x",
		"env GIT_TRACE=1 git push -f origin feature/x",
	} {
		got, ok := g.ScanPushes(cmd, "/w/repo")
		if !ok || len(got) != 1 {
			t.Errorf("%q: ok=%v got %+v, want one push", cmd, ok, got)
			continue
		}
		if got[0].Unresolved != "" {
			t.Errorf("%q: Unresolved = %q, want empty", cmd, got[0].Unresolved)
		}
	}
}

// A `cd` inside an if-branch or loop body may not run, so the directory before
// it stays a candidate.
func TestScanPushesTreatsCdInCompoundBodyAsConditional(t *testing.T) {
	g := pushScanGuard()
	got, ok := g.ScanPushes("if false; then cd /w/other; fi; git push -f origin feature/x", "/w/repo")
	if !ok || len(got) != 1 {
		t.Fatalf("ok=%v got %+v, want one push", ok, got)
	}
	if want := []string{"/w/repo"}; !reflect.DeepEqual(got[0].AlsoDirs, want) {
		t.Errorf("AlsoDirs = %q, want %q", got[0].AlsoDirs, want)
	}
}
