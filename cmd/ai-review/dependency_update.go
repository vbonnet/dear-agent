package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
)

// The SPEC reviewer builds from the repository's Go dependency graph, so a
// change to that graph can change the reviewer that reviews it. Treating "the
// file changed at all" as the boundary, however, escalates every routine
// dependency bump to a sleeping human: PR 1434 (an OpenTelemetry family bump)
// and PR 1441 (the x/crypto and fast-uri security patches) were both forced to
// needs-human-review with no finding other than "go.mod changed", which is a
// throughput killer and, for a security patch, a availability risk of its own.
//
// This file draws the boundary at the parsed delta instead. A version-only
// update to modules the manifest already required, with no new direct
// requirement, no major-version movement, no replace directive, and no go or
// toolchain change, is ordinary work: it still faces green CI, the
// five-dimension review, and the vulnerability scans, but it no longer needs a
// maintainer decision. Every other dependency-graph change keeps the
// fail-closed maintainer requirement it has today.

// reviewerDependencyReasonPrefix is the stable leading text of every
// dependency-graph escalation, so the path and cause may only follow it.
const reviewerDependencyReasonPrefix = "SPEC reviewer dependency graph change requires maintainer review ("

// reviewerDependencyReason names the refused path and, when the delta proof
// found one, the specific difference that requires maintainer judgment,
// always after reviewerDependencyReasonPrefix.
func reviewerDependencyReason(path, cause string) string {
	if cause == "" {
		return reviewerDependencyReasonPrefix + path + ")"
	}
	return reviewerDependencyReasonPrefix + path + ": " + cause + ")"
}

// withDependencyAutomationCandidate marks the AIREV-24 dependency-automation
// candidate on a plan that needs no governance review. Every AIREV-24
// candidate is also an AIREV-33 routine delta, so the candidate is evaluated
// only once the proof has cleared the dependency paths: a refused delta keeps
// its recorded cause instead of being re-parsed into a plan error, and a
// routine Dependabot update still reaches the trusted workflow's
// authenticated non-model path.
func withDependencyAutomationCandidate(ctx context.Context, plan reviewPlan, base, mergeBase, head string) (reviewPlan, error) {
	if !plan.DependencyGraphDelta.Routine || mergeBase != base || plan.ReviewNeeded ||
		len(plan.EscalationTriggers) != 0 || len(plan.HumanReasons) != 0 || len(plan.Changes) != 0 {
		return plan, nil
	}
	candidate, err := dependabotModuleOnlyCandidate(ctx, mergeBase, head)
	if err != nil {
		return reviewPlan{}, fmt.Errorf("evaluate Dependabot module-only candidate: %w", err)
	}
	plan.DependabotModuleOnlyCandidate = candidate
	return plan, nil
}

// dependencyGraphDelta is the dependency-graph slice of one authenticated diff.
// Routine is true only when every dependency path in the delta is proven to be
// an ordinary dependency version update; Causes records, in path order, why a
// delta failed that proof so the escalation says something actionable.
type dependencyGraphDelta struct {
	Paths   []string `json:"paths"`
	Routine bool     `json:"routine"`
	Causes  []string `json:"causes"`
}

// cause returns the recorded refusal for one dependency path, or the empty
// string when that path is part of a proven routine update.
func (delta dependencyGraphDelta) cause(path string) string {
	index := slices.Index(delta.Paths, path)
	if delta.Routine || index < 0 || index >= len(delta.Causes) {
		return ""
	}
	return delta.Causes[index]
}

// classifyDependencyGraphDelta proves whether the dependency-graph paths in an
// authenticated delta are an ordinary dependency version update. It is
// deliberately fail-closed on everything it cannot prove: unreadable blobs,
// unparsable manifests, workspace or vendored inputs, and any go.mod status
// other than a plain modification all stay maintainer decisions. Only a
// genuine Git or bounds failure is returned as an error.
func classifyDependencyGraphDelta(ctx context.Context, mergeBase, head string, statuses map[string]string) (dependencyGraphDelta, error) {
	delta := dependencyGraphDelta{Paths: []string{}, Causes: []string{}}
	for _, path := range slices.Sorted(maps.Keys(statuses)) {
		if specReviewDependencyPath(path) {
			delta.Paths = append(delta.Paths, path)
		}
	}
	if len(delta.Paths) == 0 {
		return delta, nil
	}

	manifests := make([]string, 0, len(delta.Paths))
	for _, path := range delta.Paths {
		cause := dependencyManifestCause(path, statuses[path])
		delta.Causes = append(delta.Causes, cause)
		if cause == "" {
			manifests = append(manifests, path)
		}
	}
	// A go.sum without its go.mod proves nothing about the requirement graph,
	// and an empty manifest set means every path already failed above.
	if !slices.Contains(manifests, "go.mod") {
		markUnprovenDependencyPaths(&delta, "cannot be proven without a modified go.mod")
		return delta, nil
	}

	blobs, err := dependencyManifestBlobs(ctx, mergeBase, head, manifests)
	if err != nil {
		return dependencyGraphDelta{}, err
	}
	if blobs == nil {
		markUnprovenDependencyPaths(&delta, "is not a regular text blob in both revisions")
		return delta, nil
	}

	if cause := manifestContentCause(blobs, slices.Contains(manifests, "go.sum")); cause != "" {
		markUnprovenDependencyPaths(&delta, cause)
		return delta, nil
	}
	// The proof is whole-delta: a routine manifest bump does not clear a
	// workspace or vendored path that was already refused above, and each
	// manifest that rode along names the refusal it shares.
	if refused := slices.IndexFunc(delta.Causes, func(cause string) bool { return cause != "" }); refused >= 0 {
		markUnprovenDependencyPaths(&delta, "is proven only together with "+delta.Paths[refused]+", which was refused")
		return delta, nil
	}
	delta.Routine = true
	return delta, nil
}

// manifestContentCause compares the base and head manifest contents and names
// why they are not a routine version update, or returns "" when they are. The
// go.sum comparison runs only when the delta modified go.sum.
func manifestContentCause(blobs *dependencyManifestPair, withGoSum bool) string {
	cause, err := moduleDependencyUpdateCause(blobs.base["go.mod"], blobs.head["go.mod"])
	if err != nil {
		return "does not parse as a Go module manifest"
	}
	if cause != "" || !withGoSum {
		return cause
	}
	safe, err := goSumChangeSafe(blobs.base["go.sum"], blobs.head["go.sum"])
	if err != nil {
		return "has an unparsable go.sum"
	}
	if !safe {
		return "rewrites the checksum of a retained module version"
	}
	return ""
}

// dependencyManifestCause rejects every dependency-graph path that is not a
// plainly modified root Go manifest. Workspace files and vendored trees carry
// build inputs this proof does not model, and an added, deleted, or retyped
// manifest has no version delta to compare.
func dependencyManifestCause(path, status string) string {
	identity := normalizedPathIdentity(path)
	if identity != "go.mod" && identity != "go.sum" {
		return "is a workspace or vendored build input rather than a module manifest"
	}
	// A case-fold alias can materialize as the build's manifest on a
	// case-insensitive checkout while escaping the exact-name checks below.
	if path != identity {
		return "is a noncanonical alias of the root " + identity
	}
	if status != "M" {
		return "is added, deleted, or retyped rather than modified"
	}
	return ""
}

// markUnprovenDependencyPaths records one shared refusal on every dependency
// path that had not already failed for a more specific reason. A refusal is
// whole-delta by construction: the manifests are proven together.
func markUnprovenDependencyPaths(delta *dependencyGraphDelta, cause string) {
	for index, existing := range delta.Causes {
		if existing == "" {
			delta.Causes[index] = cause
		}
	}
}

type dependencyManifestPair struct {
	base map[string][]byte
	head map[string][]byte
}

// dependencyManifestBlobs reads both revisions of the proven manifest paths.
// A nil pair means a path was absent or not a regular text blob, which the
// caller turns into a refusal rather than an error; Git and bounds failures
// remain errors.
func dependencyManifestBlobs(ctx context.Context, mergeBase, head string, paths []string) (*dependencyManifestPair, error) {
	baseBlobs, err := gitRegularTextBlobsBounded(ctx, mergeBase, paths, maxDependabotModuleBlobBytes, len(paths)*maxDependabotModuleBlobBytes)
	if errors.Is(err, errGitBlobNonTextual) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read merge-base dependency manifests: %w", err)
	}
	headBlobs, err := gitRegularTextBlobsBounded(ctx, head, paths, maxDependabotModuleBlobBytes, len(paths)*maxDependabotModuleBlobBytes)
	if errors.Is(err, errGitBlobNonTextual) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read head dependency manifests: %w", err)
	}
	if len(baseBlobs) != len(paths) || len(headBlobs) != len(paths) {
		return nil, nil
	}
	return &dependencyManifestPair{base: baseBlobs, head: headBlobs}, nil
}
