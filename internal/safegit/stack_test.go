package safegit

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseStackMembership_NullStackIsNotStacked(t *testing.T) {
	stacked, err := parseStackMembership([]byte(`{"number":1412,"stack":null}`), 1412)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if stacked != 0 {
		t.Fatal("a null stack must not be read as stack membership — it would " +
			"route an ordinary PR to the async transport")
	}
}

// SAFEGIT-44: GitHub omits the stack field for a PR outside a stack (live
// payloads for ordinary PRs carry no such key), so an absent field means not
// stacked. Treating it as undetermined blocked every ordinary merge.
func TestParseStackMembership_AbsentStackIsNotStacked(t *testing.T) {
	stacked, err := parseStackMembership([]byte(`{"number":1510}`), 1510)
	if err != nil {
		t.Fatalf("absent stack field: %v, want not stacked", err)
	}
	if stacked != 0 {
		t.Fatal("an absent stack field must not claim stack membership")
	}
}

func TestResolveStackMembership_AbsentFieldUsesOrdinaryTransport(t *testing.T) {
	fakeGHStackProbe(t, `{"number":1510}`)

	stacked, err := resolveStackMembership(context.Background(), 1510, "o/r")
	if err != nil || stacked != 0 {
		t.Fatalf("absent stack field: stacked=%v err=%v, want ordinary transport", stacked, err)
	}
}

// SAFEGIT-32: only a PR object for the PR asked about, with the stack key
// absent, null or an object, may choose a route. Every other reply blocks,
// both when parsed and when it comes back from the provider probe.
func TestStackMembership_MalformedOrMismatchedReplyBlocks(t *testing.T) {
	for _, tc := range []struct{ name, payload string }{
		{"empty response", ""},
		{"whitespace", "   "},
		{"null number", `{"number":null}`},
		{"top-level null", `null`},
		{"array", `[]`},
		{"empty object", `{}`},
		{"error object", `{"message":"Not Found","status":"404"}`},
		{"another PR", `{"number":1710}`},
		{"stack false", `{"number":1510,"stack":false}`},
		{"stack string", `{"number":1510,"stack":"yes"}`},
		{"number as string", `{"number":"1510"}`},
		{"not json", `not json`},
		{"truncated object", `{"number":1510`},
		{"trailing text", `{"number":1510} extra`},
		{"stack array", `{"number":1510,"stack":[]}`},
		{"stack number", `{"number":1510,"stack":0}`},
		{"stack without its number", `{"number":1510,"stack":{"id":7}}`},
		{"stack numbered zero", `{"number":1510,"stack":{"number":0}}`},
		{"stack with a text number", `{"number":1510,"stack":{"number":"7"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if stacked, err := parseStackMembership([]byte(tc.payload), 1510); err == nil {
				t.Fatalf("parse chose stacked=%v, want a blocking error", stacked)
			}
			fakeGHStackProbe(t, tc.payload)
			if stacked, err := resolveStackMembership(context.Background(), 1510, "o/r"); err == nil {
				t.Fatalf("resolve chose stacked=%v, want a blocking error", stacked)
			}
		})
	}
}

func TestResolveStackMembership_InvalidStackDoesNotEchoProviderData(t *testing.T) {
	const marker = "unexpected-provider-data"
	payload := "{\"number\":1510,\"stack\":[\n  \"" + strings.Repeat(marker, 128) + "\"\n]}"
	fakeGHStackProbe(t, payload)

	_, err := resolveStackMembership(context.Background(), 1510, "o/r")
	if err == nil {
		t.Fatal("an array must block the merge")
	}
	if msg := err.Error(); strings.Contains(msg, marker) || strings.Contains(msg, "\n") || len(msg) > 256 {
		t.Fatalf("invalid stack error echoed provider data or was too long (%d bytes)", len(msg))
	}
}

func TestParseStackMembership_StackObjectIsStacked(t *testing.T) {
	payload := []byte(`{"number":1411,"stack":{"id":1212736,"number":1528,"position":1,"size":3}}`)
	stacked, err := parseStackMembership(payload, 1411)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if stacked != 1528 {
		t.Fatal("a stack object must be read as stack membership — GraphQL merge " +
			"is refused for these PRs and the merge would fail at the transport")
	}
}

func TestBuildAsyncMergeArgs_AnchorsHeadSHA(t *testing.T) {
	args := BuildAsyncMergeArgs(1411, "vbonnet/dear-agent", "abc123def456")

	if !containsArg(args, "sha=abc123def456") {
		t.Fatalf("async merge must anchor the exact head SHA (TOCTOU parity with "+
			"--match-head-commit); got: %v", args)
	}
	if !containsArg(args, "merge_method=squash") {
		t.Fatalf("async merge must request a squash merge — it is the only method "+
			"the ruleset allows; got: %v", args)
	}
}

func TestBuildAsyncMergeArgs_TargetsAsyncRESTEndpoint(t *testing.T) {
	args := BuildAsyncMergeArgs(1411, "vbonnet/dear-agent", "deadbeef")

	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "repos/vbonnet/dear-agent/pulls/1411/merge-async") {
		t.Fatalf("async merge must target the REST merge endpoint; got: %s", joined)
	}
	if !containsArg(args, "PUT") {
		t.Fatalf("the REST merge endpoint requires PUT; got: %s", joined)
	}
	for _, forbidden := range []string{"pr", "--match-head-commit"} {
		if containsArg(args, forbidden) {
			t.Fatalf("async merge must not reuse the GraphQL argv (%q); GitHub "+
				"refuses that mutation for stacked PRs; got: %s", forbidden, joined)
		}
	}
}

func TestBuildAsyncMergeArgs_PanicsOnEmptySHA(t *testing.T) {
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("BuildAsyncMergeArgs must panic on empty headSHA — an empty " +
				"anchor would silently defeat the TOCTOU protection")
		}
	}()
	BuildAsyncMergeArgs(1, "o/r", "")
}

func TestBuildAsyncMergeArgs_EscapesNothingIntoTheSHASlot(t *testing.T) {
	// The SHA travels as a single -f value, so it can never be read as a flag.
	args := BuildAsyncMergeArgs(7, "o/r", "--delete-branch")
	if !containsArg(args, "sha=--delete-branch") {
		t.Fatalf("the head SHA must travel as one -f value; got: %v", args)
	}
}

// fakeGHStackProbe puts a gh on PATH that answers the stack-membership probe
// with the given payload, so transport selection can be tested end to end.
func fakeGHStackProbe(t *testing.T, payload string) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\nif [ \"$1\" = \"api\" ]; then printf '%s\\n' '" + payload +
		"'; exit 0; fi\nprintf 'unexpected gh invocation: %s\\n' \"$*\" >&2\nexit 2\n"
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o700); err != nil {
		t.Fatalf("write fake gh: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestResolveStackMembership_StackedPRUsesAsyncTransport(t *testing.T) {
	fakeGHStackProbe(t, `{"number":1411,"stack":{"id":1212736,"number":1528,"position":1,"size":3}}`)

	stacked, err := resolveStackMembership(context.Background(), 1411, "vbonnet/dear-agent")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if stacked != 1528 {
		t.Fatal("a PR with a stack object must be routed as stacked")
	}
	args := mergeArgsForTransport(stacked != 0, 1411, "vbonnet/dear-agent", "abc123")
	if !containsArg(args, "PUT") || containsArg(args, "pr") {
		t.Fatalf("stacked PR must merge through the async REST endpoint; got: %v", args)
	}
}

func TestResolveStackMembership_OrdinaryPRKeepsGraphQLTransport(t *testing.T) {
	fakeGHStackProbe(t, `{"number":1510,"stack":null}`)

	stacked, err := resolveStackMembership(context.Background(), 1510, "vbonnet/dear-agent")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if stacked != 0 {
		t.Fatal("a PR with a null stack must not be routed as stacked")
	}
	args := mergeArgsForTransport(stacked != 0, 1510, "vbonnet/dear-agent", "abc123")
	if !containsArg(args, "--match-head-commit") {
		t.Fatalf("ordinary PRs must keep the GraphQL path and its TOCTOU anchor; got: %v", args)
	}
}

func TestResolveStackMembership_ProbeFailureIsReportedNotGuessed(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatalf("write fake gh: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	if _, err := resolveStackMembership(context.Background(), 1, "o/r"); err == nil {
		t.Fatal("an unresolvable stack membership must fail loudly — defaulting " +
			"either way merges through a transport the provider may refuse")
	}
}

// An explicit credential denial on the stack probe is as terminal as one on
// the completion read: without the sentinel, watch mode reruns the gates into
// the same denial until its timeout. A plain failure stays retryable.
func TestResolveStackMembership_AccessDenialIsTerminal(t *testing.T) {
	for _, tc := range []struct {
		stderr string
		denied bool
	}{
		{stderr: "gh: Bad credentials (HTTP 401)", denied: true},
		{stderr: "gh: Resource not accessible by integration (HTTP 403)", denied: true},
		{stderr: "gh: API rate limit exceeded (HTTP 403)", denied: false},
		{stderr: "gh: connection reset by peer", denied: false},
	} {
		dir := t.TempDir()
		script := "#!/bin/sh\necho '" + tc.stderr + "' >&2\nexit 1\n"
		if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o700); err != nil {
			t.Fatalf("write fake gh: %v", err)
		}
		t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

		_, err := resolveStackMembership(context.Background(), 1, "o/r")
		if err == nil {
			t.Fatalf("%q: probe failure must be reported", tc.stderr)
		}
		if got := errors.Is(err, errProviderAuthDenied); got != tc.denied {
			t.Errorf("%q: errors.Is(err, errProviderAuthDenied) = %v, want %v (err: %v)",
				tc.stderr, got, tc.denied, err)
		}
	}
}

// mergeArgsForTransport must not talk to the provider. The stack probe runs
// before the base-freshness gate precisely so that no provider round trip sits
// between the freshness proof and the merge; a probe there would let the base
// advance unchecked for the probe's whole timeout.
func TestMergeArgsForTransport_MakesNoProviderCall(t *testing.T) {
	dir := t.TempDir()
	// A gh that fails loudly if anything invokes it during argv construction.
	if err := os.WriteFile(filepath.Join(dir, "gh"),
		[]byte("#!/bin/sh\necho 'gh must not run between the freshness gate and the merge' >&2\nexit 3\n"),
		0o700); err != nil {
		t.Fatalf("write fake gh: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	for _, stacked := range []bool{true, false} {
		args := mergeArgsForTransport(stacked, 42, "o/r", "abc123")
		if len(args) == 0 {
			t.Fatalf("stacked=%v: expected merge argv", stacked)
		}
		if !containsArg(args, "sha=abc123") && !containsArg(args, "abc123") {
			t.Fatalf("stacked=%v: merge argv lost the head anchor: %v", stacked, args)
		}
	}
}

// The question is whether the ref still exists, not whether the repository was
// configured to remove it: branch-reaper exists because that setting missed 14
// of 1032 merged branches.
func TestRemoteHeadSurvives_ReadsTheRefItself(t *testing.T) {
	for _, tc := range []struct {
		name   string
		script string
		want   bool
	}{
		{
			name:   "ref still present",
			script: "#!/bin/sh\nprintf '%s' '{\"ref\":\"refs/heads/topic\",\"object\":{\"sha\":\"a\",\"type\":\"commit\"}}'\n",
			want:   true,
		},
		{
			// Absent ref, and refs are readable, so the absence is proof.
			name: "ref already deleted",
			script: "#!/bin/sh\ncase \"$*\" in\n  *refs/heads?per_page=1*) printf '%s\\n' '[{\"ref\":\"refs/heads/main\"}]' ;;\n" +
				"  *) printf '%s\\n' 'gh: Not Found (HTTP 404)' >&2; exit 1 ;;\nesac\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(tc.script), 0o700); err != nil {
				t.Fatalf("write fake gh: %v", err)
			}
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

			got, err := remoteHeadSurvives(context.Background(), "o/r", "topic")
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("remoteHeadSurvives() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRemoteHeadSurvives_RequiresAHeadRepository(t *testing.T) {
	if _, err := remoteHeadSurvives(context.Background(), "", "topic"); err == nil {
		t.Fatal("a fork head lives in another repository, so an unresolved head " +
			"repo must be an error rather than a read against the base repo")
	}
}

func TestRemoteHeadSurvives_ReportsProbeFailure(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "gh"),
		[]byte("#!/bin/sh\nprintf '%s\\n' 'gh: Bad credentials (HTTP 401)' >&2\nexit 1\n"), 0o700); err != nil {
		t.Fatalf("write fake gh: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	survives, err := remoteHeadSurvives(context.Background(), "o/r", "topic")
	if err == nil {
		t.Fatal("an unreadable ref must be reported, not treated as deleted")
	}
	if survives {
		t.Fatal("a failed probe must not claim the branch survives")
	}
}

// The stack probe runs on every merge, so an unbounded wait here would stall
// every merge, not just this one. It must bound pipe draining the way the other
// mandatory provider read does.
func TestResolveStackMembership_BoundsDescendantHeldPipe(t *testing.T) {
	dir := t.TempDir()
	// gh exits immediately but leaves a descendant holding stdout.
	script := "#!/bin/sh\nsleep 30 &\nprintf '%s\\n' '{\"number\":1,\"stack\":null}'\nexit 0\n"
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o700); err != nil {
		t.Fatalf("write fake gh: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	done := make(chan error, 1)
	go func() {
		_, err := resolveStackMembership(context.Background(), 1, "o/r")
		done <- err
	}()
	select {
	case <-done:
		// Returned promptly: the WaitDelay bound did its job.
	case <-time.After(20 * time.Second):
		t.Fatal("stack probe blocked on a descendant-held pipe; it must set a " +
			"finite WaitDelay or a hung credential helper stalls every merge")
	}
}

// GitHub answers 404 both for a ref that is gone and for one the token cannot
// see. A private fork head produces the latter, and treating it as deletion
// would silently drop the retention report this exists to produce.
func TestRemoteHeadSurvives_AmbiguousNotFoundIsUnknown(t *testing.T) {
	dir := t.TempDir()
	// Both the ref read and the repository read are refused.
	script := "#!/bin/sh\nprintf '%s\\n' 'gh: Not Found (HTTP 404)' >&2\nexit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o700); err != nil {
		t.Fatalf("write fake gh: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	survives, err := remoteHeadSurvives(context.Background(), "o/private-fork", "topic")
	if err == nil {
		t.Fatal("an inaccessible repository makes a missing ref ambiguous; it must " +
			"be reported as unknown rather than classified as deleted")
	}
	if survives {
		t.Fatal("an ambiguous result must not claim the branch survives either")
	}
}

// A fine-grained credential can read repository metadata while lacking
// Contents, in which case the ref request 404s for authorization reasons and
// the branch may well survive. Metadata access is not ref-read access.
func TestRemoteHeadSurvives_MetadataAccessIsNotRefAccess(t *testing.T) {
	dir := t.TempDir()
	// repos/<r> succeeds; anything touching refs is refused.
	// git/ref/<x> is the single-ref read and git/refs/... the listing; both are
	// refused, while plain repository metadata succeeds.
	script := "#!/bin/sh\ncase \"$*\" in\n  *git/ref*) printf '%s\\n' 'gh: Not Found (HTTP 404)' >&2; exit 1 ;;\n" +
		"  *) printf '%s\\n' '{\"full_name\":\"o/r\"}' ;;\nesac\n"
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o700); err != nil {
		t.Fatalf("write fake gh: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	survives, err := remoteHeadSurvives(context.Background(), "o/private-fork", "topic")
	if err == nil {
		t.Fatal("metadata access must not be accepted as proof that a missing ref " +
			"is deleted; the outcome is unknown")
	}
	if survives {
		t.Fatal("an ambiguous result must not claim the branch survives either")
	}
}
