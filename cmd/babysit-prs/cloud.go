package main

import (
	"context"
	"fmt"
	"time"

	"github.com/vbonnet/dear-agent/internal/safegit"
)

// The two steps that go through `gh pr` elsewhere, for a session where GitHub
// refuses it. Both use internal/safegit, which stops on an incomplete answer.

const (
	cloudListTimeout   = 60 * time.Second
	cloudUpdateTimeout = 60 * time.Second
)

// cloudListOpenPRs returns every open, non-draft PR, newest first. The list is
// always complete, so the backpressure check needs no limit here.
func cloudListOpenPRs(repo string) ([]openPR, error) {
	ctx, cancel := context.WithTimeout(context.Background(), cloudListTimeout)
	defer cancel()
	all, err := safegit.CloudOpenPRs(ctx, repo)
	if err != nil {
		return nil, err
	}
	var ready []openPR
	for _, pr := range all {
		if !pr.IsDraft {
			ready = append(ready, openPR{Number: pr.Number, Title: pr.Title, HeadRefName: pr.HeadRefName})
		}
	}
	return ready, nil
}

// cloudUpdateBranch brings a PR's branch up to date by merging its base in,
// pinned to the head commit it read.
func cloudUpdateBranch(repo string, prNum int, dryRun bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), cloudUpdateTimeout)
	defer cancel()
	res, err := safegit.SafeRebasePR(ctx, safegit.PRRebaseConfig{Repo: repo, PR: prNum, DryRun: dryRun}, nil)
	if err != nil {
		return err
	}
	switch {
	case res.AlreadyCurrent:
		fmt.Printf("  update-branch: already up to date with %s\n", res.BaseRef)
	case res.Updated:
		fmt.Printf("  update-branch: GitHub is merging %s into %s\n", res.BaseRef, res.HeadRef)
	}
	return nil
}
