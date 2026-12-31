package main

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/vbonnet/dear-agent/internal/safegit"
)

// A Claude Code cloud session refuses GraphQL, and with it `gh pr list`. This
// file fills in the same ghPR from REST, so everything after it runs unchanged.
// REST's list leaves out whether a pull request can be merged, so each one the
// loop may act on is read by itself too.

const cloudPRFields = "number,title,state,baseRefName,headRefName,headRefOid,isDraft,mergeable,mergeStateStatus,labels,author,isCrossRepository,reviews"

func cloudOpenPRs(ctx context.Context, repo string, maxOpen int) ([]ghPR, error) {
	listCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	open, err := safegit.CloudOpenPRs(listCtx, repo)
	if err != nil {
		return nil, err
	}
	overCap := len(open) > maxOpen
	prs := make([]ghPR, 0, len(open))
	for _, p := range open {
		listed := ghPR{
			Number: p.Number, Title: p.Title, IsDraft: p.IsDraft,
			BaseRefName: p.BaseRefName, HeadRefName: p.HeadRefName, HeadRefOid: p.HeadRefOid,
			IsCrossRepository: p.IsCrossRepository,
		}
		listed.Author.Login = p.Author
		// The caller only counts the rest, so they need no read of their own.
		if overCap || !safegit.TrustedPRAuthor(repo, p.Author, p.IsCrossRepository) {
			prs = append(prs, listed)
			continue
		}
		// Nothing else about a draft can change what the loop does with it.
		if p.IsDraft {
			listed.unread = "a draft is left alone, so it was not read"
			prs = append(prs, listed)
			continue
		}
		pr, isOpen, err := cloudReadPR(ctx, p.Number, repo)
		switch {
		case ctx.Err() != nil:
			return nil, fmt.Errorf("reading PR #%d: %w", p.Number, ctx.Err())
		case err != nil:
			listed.unread = fmt.Sprintf("the pull request could not be read: %v", err)
			prs = append(prs, listed)
		case isOpen:
			prs = append(prs, pr)
		}
	}
	return prs, nil
}

// cloudReadPR reads one pull request, and reports whether it is still open.
func cloudReadPR(ctx context.Context, number int, repo string) (ghPR, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	out, err := safegit.CloudPRView(ctx, number, repo, cloudPRFields)
	if err != nil {
		return ghPR{}, false, err
	}
	var view struct {
		ghPR
		State   string        `json:"state"`
		Reviews []cloudReview `json:"reviews"`
	}
	if err := json.Unmarshal(out, &view); err != nil {
		return ghPR{}, false, fmt.Errorf("parsing PR #%d: %w", number, err)
	}
	if changesRequested(view.Reviews) {
		view.ReviewDecision = "CHANGES_REQUESTED"
	}
	return view.ghPR, view.State == "OPEN", nil
}

type cloudReview struct {
	Author struct {
		Login string `json:"login"`
	} `json:"author"`
	State string `json:"state"`
}

// changesRequested stands in for GitHub's review decision, which only GraphQL
// has and of which the loop uses this one value. It is stricter in two ways.
//
// A dismissal clears only the review it was made on, because REST does not say
// whether that review had approved or requested changes. An older request by the
// same reviewer then stands until a person dismisses it too.
//
// GitHub counts only reviewers with write access, which the reviews don't tell.
// Every reviewer counts here, and a person can dismiss a review that should not.
func changesRequested(reviews []cloudReview) bool {
	requested := make(map[string]bool)
	for _, r := range reviews {
		login := r.Author.Login
		switch r.State {
		case "CHANGES_REQUESTED":
			requested[login] = true
		case "APPROVED":
			// Deleted accounts share one name, so one cannot answer for another.
			if login != "" && login != "ghost" {
				delete(requested, login)
			}
		}
	}
	return len(requested) > 0
}
