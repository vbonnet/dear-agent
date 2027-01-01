package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vbonnet/dear-agent/internal/mergeloop"
	"github.com/vbonnet/dear-agent/internal/safegit"
)

func TestMergeLoopUsesSharedRequiredProjection(t *testing.T) {
	installMergeLoopFakeGH(t, `
case "$*" in
  "pr list"*) printf '%s\n' '[{"number":42,"baseRefName":"main","title":"test","headRefName":"feature","headRefOid":"abc","isDraft":false,"mergeable":"MERGEABLE","mergeStateStatus":"UNSTABLE","reviewDecision":"","labels":[],"files":[],"author":{"login":"owner"},"isCrossRepository":false}]' ;;
  "pr checks 42 --repo owner/repo --json name,state") printf '%s\n' '[{"name":"Required","state":"SUCCESS"},{"name":"Advisory","state":"FAILURE"}]'; exit 1 ;;
  "pr view 42 --repo owner/repo --json baseRefName") printf '%s\n' '{"baseRefName":"main"}' ;;
  "api --paginate --slurp repos/owner/repo/pulls/42/files?per_page=100") printf '%s\n' '[[{"filename":"README.md"}]]' ;;
  "api --paginate --slurp repos/owner/repo/rules/branches/main?per_page=100") printf '%s\n' '[[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"Required"}]}}]]' ;;
  "api repos/owner/repo/branches/main/protection/required_status_checks") printf '%s\n' 'gh: Branch not protected (HTTP 404)' >&2; exit 1 ;;
  "pr checks 42 --repo owner/repo --required --json name,state") printf '%s\n' '[{"name":"Required","state":"SUCCESS"}]' ;;
  *) printf '%s\n' "unexpected gh invocation: $*" >&2; exit 2 ;;
esac
`)
	prs, err := (&ghLister{}).ListOpen(context.Background(), "owner/repo", 50)
	if err != nil {
		t.Fatalf("ListOpen() error = %v", err)
	}
	if len(prs) != 1 || len(prs[0].Checks) != 1 {
		t.Fatalf("provider-required checks = %#v", prs)
	}
	check := prs[0].Checks[0]
	if check.Name != "Required" || !check.Required || check.Verdict != mergeloop.CheckPass {
		t.Fatalf("normalized provider-required check = %#v", check)
	}
	if got := mergeloop.NewPolicy().Classify(prs[0], 0, false); got.State != mergeloop.StateGreen {
		t.Fatalf("advisory UNSTABLE history affected classification: %#v", got)
	}
}

func TestMergeLoopPreservesAuthoritativeEmptyFallback(t *testing.T) {
	installMergeLoopFakeGH(t, `
case "$*" in
  "pr list"*) printf '%s\n' '[{"number":42,"baseRefName":"main","title":"test","headRefName":"feature","headRefOid":"abc","isDraft":false,"mergeable":"MERGEABLE","mergeStateStatus":"UNSTABLE","reviewDecision":"","labels":[],"files":[],"author":{"login":"owner"},"isCrossRepository":false}]' ;;
  "pr view 42 --repo owner/repo --json baseRefName") printf '%s\n' '{"baseRefName":"main"}' ;;
  "api --paginate --slurp repos/owner/repo/pulls/42/files?per_page=100") printf '%s\n' '[[{"filename":"README.md"}]]' ;;
  "api --paginate --slurp repos/owner/repo/rules/branches/main?per_page=100") printf '%s\n' '[[]]' ;;
  "api repos/owner/repo/branches/main/protection/required_status_checks") printf '%s\n' 'gh: Branch not protected (HTTP 404)' >&2; exit 1 ;;
  "pr checks 42 --repo owner/repo --required --json name,state") printf '%s\n' "no required checks reported on the 'feature' branch" >&2; exit 1 ;;
  "pr checks 42 --repo owner/repo --json name,state") printf '%s\n' '[{"name":"Advisory","state":"FAILURE"}]'; exit 1 ;;
  *) printf '%s\n' "unexpected gh invocation: $*" >&2; exit 2 ;;
esac
`)
	prs, err := (&ghLister{}).ListOpen(context.Background(), "owner/repo", 50)
	if err != nil {
		t.Fatalf("ListOpen() error = %v", err)
	}
	if len(prs) != 1 || len(prs[0].Checks) != 1 {
		t.Fatalf("authoritative-empty fallback checks = %#v", prs)
	}
	check := prs[0].Checks[0]
	if check.Name != "Advisory" || !check.Required || check.Verdict != mergeloop.CheckFail {
		t.Fatalf("normalized fallback check = %#v", check)
	}
	if got := mergeloop.NewPolicy().Classify(prs[0], 0, false); got.State != mergeloop.StateCIFailing {
		t.Fatalf("failed fallback check classification = %#v", got)
	}
}

func TestMergeLoopMapsProjectedRequiredStatuses(t *testing.T) {
	checks, err := mergeLoopChecks([]safegit.RequiredCheck{
		{Name: "pass", Status: safegit.RequiredCheckPassing},
		{Name: "pending", Status: safegit.RequiredCheckPending},
		{Name: "fail", Status: safegit.RequiredCheckFailing},
	})
	if err != nil {
		t.Fatalf("mergeLoopChecks() error = %v", err)
	}
	want := []mergeloop.CheckVerdict{mergeloop.CheckPass, mergeloop.CheckPending, mergeloop.CheckFail}
	for i, verdict := range want {
		if checks[i].Verdict != verdict || !checks[i].Required {
			t.Fatalf("mapped check %d = %#v, want verdict %v and required", i, checks[i], verdict)
		}
	}
	if _, err := mergeLoopChecks([]safegit.RequiredCheck{{Name: "unknown", Status: 255}}); err == nil {
		t.Fatal("unknown safegit status must fail closed")
	}
}

func TestMergeLoopDefersOnlyUnavailableProjection(t *testing.T) {
	sentinel := errors.New("required projection unavailable")
	installMergeLoopFakeGH(t, `
case "$*" in
  "pr list"*) printf '%s\n' '[{"number":41,"baseRefName":"main","title":"blocked","author":{"login":"owner"}},{"number":42,"baseRefName":"main","title":"ready","author":{"login":"owner"}}]' ;;
  *) printf '%s\n' "unexpected gh invocation: $*" >&2; exit 2 ;;
esac
`)
	lister := &ghLister{files: noChangedFiles, project: func(_ context.Context, pr int, _ string) ([]safegit.RequiredCheck, error) {
		if pr == 41 {
			return nil, sentinel
		}
		return []safegit.RequiredCheck{{Name: "Build", Status: safegit.RequiredCheckPassing}}, nil
	}}
	prs, err := lister.ListOpen(context.Background(), "owner/repo", 50)
	if err != nil {
		t.Fatalf("ListOpen() error = %v", err)
	}
	if len(prs) != 2 {
		t.Fatalf("PR count = %d, want 2: %#v", len(prs), prs)
	}
	if prs[0].CheckProjectionError == "" || len(prs[0].Checks) != 0 {
		t.Fatalf("unavailable projection PR = %#v", prs[0])
	}
	if prs[1].CheckProjectionError != "" || len(prs[1].Checks) != 1 || prs[1].Checks[0].Verdict != mergeloop.CheckPass {
		t.Fatalf("later independent PR = %#v", prs[1])
	}
	policy := mergeloop.NewPolicy()
	if got := policy.Classify(prs[0], 0, false).State; got != mergeloop.StateCIPending {
		t.Fatalf("unavailable projection state = %s, want %s", got, mergeloop.StateCIPending)
	}
	if got := policy.Classify(prs[1], 0, false).State; got != mergeloop.StateGreen {
		t.Fatalf("later independent PR state = %s, want %s", got, mergeloop.StateGreen)
	}
}

func TestMergeLoopDefersOnlyUnknownProjectedStatus(t *testing.T) {
	installMergeLoopFakeGH(t, `
case "$*" in
  "pr list"*) printf '%s\n' '[{"number":41,"baseRefName":"main","title":"unknown","author":{"login":"owner"}},{"number":42,"baseRefName":"main","title":"ready","author":{"login":"owner"}}]' ;;
  *) printf '%s\n' "unexpected gh invocation: $*" >&2; exit 2 ;;
esac
`)
	lister := &ghLister{files: noChangedFiles, project: func(_ context.Context, pr int, _ string) ([]safegit.RequiredCheck, error) {
		if pr == 41 {
			return []safegit.RequiredCheck{{Name: "Build", Status: 255}}, nil
		}
		return []safegit.RequiredCheck{{Name: "Build", Status: safegit.RequiredCheckPassing}}, nil
	}}
	prs, err := lister.ListOpen(context.Background(), "owner/repo", 50)
	if err != nil {
		t.Fatalf("ListOpen() error = %v", err)
	}
	if len(prs) != 2 || prs[0].CheckProjectionError == "" || prs[1].CheckProjectionError != "" {
		t.Fatalf("normalization isolation = %#v", prs)
	}
}

func TestMergeLoopAbortsWhenParentContextCanceled(t *testing.T) {
	installMergeLoopFakeGH(t, `
case "$*" in
  "pr list"*) printf '%s\n' '[{"number":41,"baseRefName":"main","title":"canceled","author":{"login":"owner"}}]' ;;
  *) printf '%s\n' "unexpected gh invocation: $*" >&2; exit 2 ;;
esac
`)
	ctx, cancel := context.WithCancel(context.Background())
	lister := &ghLister{files: noChangedFiles, project: func(context.Context, int, string) ([]safegit.RequiredCheck, error) {
		cancel()
		return nil, context.Canceled
	}}
	_, err := lister.ListOpen(ctx, "owner/repo", 50)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("parent cancellation error = %v, want context.Canceled", err)
	}
}

func TestMergeLoopSkipsProjectionWhenOpenPRsExceedCap(t *testing.T) {
	installMergeLoopFakeGH(t, `
case "$*" in
  "pr list"*) printf '%s\n' '[{"number":41,"baseRefName":"main","title":"one","author":{"login":"owner"}},{"number":42,"baseRefName":"main","title":"two","author":{"login":"owner"}}]' ;;
  *) printf '%s\n' "unexpected gh invocation: $*" >&2; exit 2 ;;
esac
`)
	projectCalls := 0
	lister := &ghLister{files: noChangedFiles, project: func(context.Context, int, string) ([]safegit.RequiredCheck, error) {
		projectCalls++
		return nil, errors.New("projector should not be called")
	}}
	prs, err := lister.ListOpen(context.Background(), "owner/repo", 1)
	if err != nil {
		t.Fatalf("ListOpen() error = %v", err)
	}
	if projectCalls != 0 {
		t.Fatalf("required projection calls = %d, want 0", projectCalls)
	}
	if len(prs) != 2 || prs[0].Number != 41 || prs[1].Number != 42 {
		t.Fatalf("metadata-only PRs = %#v", prs)
	}
}

func installMergeLoopFakeGH(t *testing.T, body string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "gh")
	defaultBranch := `if [ "$*" = "api repos/owner/repo --jq .default_branch" ]; then echo "${DEFAULT_BRANCH:-main}"; exit; fi
`
	if err := os.WriteFile(path, []byte("#!/bin/sh\nset -eu\n"+defaultBranch+body), 0o700); err != nil {
		t.Fatalf("write fake gh: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestMergeLoopIgnoresUntrustedAuthors(t *testing.T) {
	installMergeLoopFakeGH(t, `
case "$*" in
  "pr list"*) printf '%s\n' '[{"number":41,"baseRefName":"main","title":"stranger","author":{"login":"someone"}},{"number":42,"baseRefName":"main","title":"fork","author":{"login":"owner"},"isCrossRepository":true},{"number":43,"baseRefName":"main","title":"no author"},{"number":44,"baseRefName":"main","title":"deps","author":{"login":"app/dependabot"}},{"number":45,"baseRefName":"main","title":"mine","author":{"login":"Owner"}}]' ;;
  *) printf '%s\n' "unexpected gh invocation: $*" >&2; exit 2 ;;
esac
`)
	lister := &ghLister{files: noChangedFiles, project: func(context.Context, int, string) ([]safegit.RequiredCheck, error) {
		return nil, nil
	}}
	prs, err := lister.ListOpen(context.Background(), "owner/repo", 50)
	if err != nil {
		t.Fatalf("ListOpen() error = %v", err)
	}
	var got []int
	for _, pr := range prs {
		got = append(got, pr.Number)
	}
	if len(got) != 2 || got[0] != 44 || got[1] != 45 {
		t.Fatalf("ListOpen() kept PRs %v, want [44 45]", got)
	}
}

// A PR stacked on another one targets that one's branch, which has no required
// checks. Merging it there would fold it into the other PR.
func TestMergeLoopLeavesStackedPRsAlone(t *testing.T) {
	installMergeLoopFakeGH(t, `
case "$*" in
  "pr list"*) printf '%s\n' '[{"number":41,"baseRefName":"trunk","author":{"login":"owner"}},{"number":42,"baseRefName":"feat/parent","author":{"login":"owner"}},{"number":43,"baseRefName":"main","author":{"login":"app/dependabot"}},{"number":44,"author":{"login":"owner"}}]' ;;
  *) printf '%s\n' "unexpected gh invocation: $*" >&2; exit 2 ;;
esac
`)
	lister := &ghLister{files: noChangedFiles, project: func(context.Context, int, string) ([]safegit.RequiredCheck, error) {
		return nil, nil
	}}
	t.Setenv("DEFAULT_BRANCH", "trunk")
	prs, err := lister.ListOpen(t.Context(), "owner/repo", 50)
	if err != nil || len(prs) != 1 || prs[0].Number != 41 {
		t.Errorf("ListOpen() = %+v, error %v, want only PR 41", prs, err)
	}

	t.Setenv("DEFAULT_BRANCH", " ")
	if prs, err := lister.ListOpen(t.Context(), "owner/repo", 50); err == nil {
		t.Errorf("ListOpen() = %+v without a default branch, want an error", prs)
	}
}

// Untrusted PRs still count toward the backpressure cap. Filtering them out
// first would let one trusted PR plus a stranger's slip under a cap of 1 and
// reach required-check projection and a merge.
func TestMergeLoopBackpressureCountsUntrustedPRs(t *testing.T) {
	installMergeLoopFakeGH(t, `
case "$*" in
  "pr list"*) printf '%s\n' '[{"number":41,"baseRefName":"main","title":"mine","author":{"login":"owner"}},{"number":42,"baseRefName":"main","title":"stranger","author":{"login":"someone"}}]' ;;
  *) printf '%s\n' "unexpected gh invocation: $*" >&2; exit 2 ;;
esac
`)
	projectCalls := 0
	lister := &ghLister{files: noChangedFiles, project: func(context.Context, int, string) ([]safegit.RequiredCheck, error) {
		projectCalls++
		return nil, nil
	}}
	prs, err := lister.ListOpen(context.Background(), "owner/repo", 1)
	if err != nil {
		t.Fatalf("ListOpen() error = %v", err)
	}
	if len(prs) <= 1 {
		t.Fatalf("ListOpen() returned %d PRs, want more than the cap of 1 so the driver applies backpressure", len(prs))
	}
	if projectCalls != 0 {
		t.Fatalf("required projection calls = %d, want 0 above the cap", projectCalls)
	}
}

func noChangedFiles(context.Context, int, string) ([]string, bool, error) {
	return []string{"README.md"}, false, nil
}

// A rename is reported by GitHub with the destination path in `filename` and
// the source in `previous_filename`. Moving a file out of a sensitive
// directory must still count as touching that directory.
func TestMergeLoopCountsBothSidesOfARename(t *testing.T) {
	installMergeLoopFakeGH(t, `
case "$*" in
  "pr list"*) printf '%s\n' '[{"number":42,"baseRefName":"main","title":"move","mergeable":"MERGEABLE","mergeStateStatus":"CLEAN","author":{"login":"owner"}}]' ;;
  "api --paginate --slurp repos/owner/repo/pulls/42/files?per_page=100") printf '%s\n' '[[{"filename":"cmd/relocated/main.go","previous_filename":"cmd/safe-merge/main.go","status":"renamed"}]]' ;;
  *) printf '%s\n' "unexpected gh invocation: $*" >&2; exit 2 ;;
esac
`)
	lister := &ghLister{project: func(context.Context, int, string) ([]safegit.RequiredCheck, error) {
		return []safegit.RequiredCheck{{Name: "Build", Status: safegit.RequiredCheckPassing}}, nil
	}}
	prs, err := lister.ListOpen(context.Background(), "owner/repo", 50)
	if err != nil {
		t.Fatalf("ListOpen() error = %v", err)
	}
	if len(prs) != 1 {
		t.Fatalf("PR count = %d, want 1", len(prs))
	}
	want := map[string]bool{"cmd/relocated/main.go": true, "cmd/safe-merge/main.go": true}
	if len(prs[0].ChangedFiles) != len(want) {
		t.Fatalf("changed files = %v, want both sides of the rename", prs[0].ChangedFiles)
	}
	for _, f := range prs[0].ChangedFiles {
		if !want[f] {
			t.Fatalf("unexpected changed file %q in %v", f, prs[0].ChangedFiles)
		}
	}
	if got := mergeloop.NewPolicy().Classify(prs[0], 0, false).State; got != mergeloop.StateBlockedPolicy {
		t.Fatalf("rename out of cmd/safe-merge classified %s, want %s", got, mergeloop.StateBlockedPolicy)
	}
}

// A changed-file list that cannot be read must never let a PR reach green.
func TestMergeLoopUnreadableChangedFilesStaysPending(t *testing.T) {
	installMergeLoopFakeGH(t, `
case "$*" in
  "pr list"*) printf '%s\n' '[{"number":42,"baseRefName":"main","title":"x","mergeable":"MERGEABLE","mergeStateStatus":"CLEAN","author":{"login":"owner"}}]' ;;
  *) printf '%s\n' "unexpected gh invocation: $*" >&2; exit 2 ;;
esac
`)
	lister := &ghLister{project: func(context.Context, int, string) ([]safegit.RequiredCheck, error) {
		return []safegit.RequiredCheck{{Name: "Build", Status: safegit.RequiredCheckPassing}}, nil
	}}
	prs, err := lister.ListOpen(context.Background(), "owner/repo", 50)
	if err != nil {
		t.Fatalf("ListOpen() error = %v", err)
	}
	if len(prs) != 1 || prs[0].ChangedFilesError == "" {
		t.Fatalf("unreadable changed files not recorded: %#v", prs)
	}
	if got := mergeloop.NewPolicy().Classify(prs[0], 0, false).State; got != mergeloop.StateCIPending {
		t.Fatalf("unreadable changed files classified %s, want %s", got, mergeloop.StateCIPending)
	}
}

func TestFlattenChangedFilesMarksProviderCap(t *testing.T) {
	page := make([]restChangedFile, restChangedFileCap)
	for i := range page {
		page[i] = restChangedFile{Filename: "docs/f.md"}
	}
	if _, truncated, err := flattenChangedFiles([][]restChangedFile{page}); err != nil || !truncated {
		t.Fatalf("list at the provider cap: truncated=%v err=%v, want truncated", truncated, err)
	}
	if _, truncated, err := flattenChangedFiles([][]restChangedFile{page[:1]}); err != nil || truncated {
		t.Fatalf("short list: truncated=%v err=%v, want complete", truncated, err)
	}
	if _, _, err := flattenChangedFiles([][]restChangedFile{{{PreviousFilename: "a"}}}); err == nil {
		t.Fatal("entry with no filename accepted")
	}
	// A missing list must not read as a pull request that changes nothing.
	for _, pages := range [][][]restChangedFile{nil, {page[:1], nil}} {
		if _, _, err := flattenChangedFiles(pages); err == nil {
			t.Fatalf("%d pages with a missing list accepted", len(pages))
		}
	}
	if files, _, err := flattenChangedFiles([][]restChangedFile{{}}); err != nil || len(files) != 0 {
		t.Fatalf("empty list: %v, %v", files, err)
	}
}

// The rebase adapter's arguments must stay a contract safe-rebase accepts.
func TestSafeRebaseArgsContract(t *testing.T) {
	got := strings.Join(safeRebaseArgs("vbonnet/dear-agent", 42), " ")
	if got != "--pr 42 --repo vbonnet/dear-agent" {
		t.Fatalf("safeRebaseArgs = %q", got)
	}
}

func TestCanceledMerge(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("SAFE_MERGE_AUDIT_DIR", t.TempDir())
	installMergeLoopFakeGH(t, "echo unexpected provider call >&2; exit 2")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	pr := mergeloop.PR{Number: 7, BaseRefName: "main", HeadSHA: reviewedSHA}
	err := (&safeMerger{dryRun: true}).Merge(ctx, "owner/repo", pr)
	if !errors.Is(err, context.Canceled) || !errors.Is(err, mergeloop.ErrMergeNotStarted) {
		t.Fatalf("want cancellation before any request, got %v", err)
	}
}
