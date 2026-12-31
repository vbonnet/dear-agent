package main

import (
	"context"
	"fmt"
	"time"

	"github.com/vbonnet/dear-agent/internal/safegit"
)

// A Claude Code cloud session refuses GraphQL and offers routes of its own for
// review threads. This file fills in the same reviewThread from them, so the
// rules on what may be resolved and what blocks a merge run unchanged.

func cloudRead(ctx context.Context, args ...string) ([]byte, error) {
	return ghJSON(ctx, 30*time.Second, args)
}

func cloudListThreads(ctx context.Context, repo string, pr int) ([]reviewThread, error) {
	listed, err := safegit.CloudReviewThreads(ctx, cloudRead, repo, pr)
	if err != nil {
		return nil, err
	}
	threads := make([]reviewThread, 0, len(listed))
	for _, l := range listed {
		t, err := cloudThread(l)
		if err != nil {
			return nil, fmt.Errorf("reading review thread %s: %w", l.Ref, err)
		}
		threads = append(threads, t)
	}
	return threads, nil
}

// cloudThread fails on a comment without its text or times. Whether a finding
// blocks, and whether a person answered it later, is judged by those, and a gap
// in them could read as a finding that is harmless or answered.
func cloudThread(l safegit.CloudThread) (reviewThread, error) {
	t := reviewThread{id: l.Ref.String(), isResolved: l.IsResolved, truncated: l.Gap != ""}
	for i, c := range l.Comments {
		if c.Body == nil {
			return reviewThread{}, fmt.Errorf("comment %d has no text", i+1)
		}
		created, err := time.Parse(time.RFC3339, c.CreatedAt)
		if err != nil {
			return reviewThread{}, fmt.Errorf("comment %d has no creation time: %w", i+1, err)
		}
		// REST has no edit history. Every edit moves the update time, and
		// anything else that moves it only makes a finding look newer than an
		// answer to it, which blocks.
		updated, err := time.Parse(time.RFC3339, c.UpdatedAt)
		if err != nil {
			return reviewThread{}, fmt.Errorf("comment %d has no update time: %w", i+1, err)
		}
		t.comments = append(t.comments, threadComment{
			author: c.Author, body: *c.Body, typename: c.AuthorType,
			createdAt: created, lastEditedAt: updated,
		})
	}
	return t, nil
}

func cloudFetchThread(ctx context.Context, threadID string) (reviewThread, error) {
	ref, err := safegit.ParseCloudThreadRef(threadID)
	if err != nil {
		return reviewThread{}, err
	}
	threads, err := cloudListThreads(ctx, ref.Repo, ref.PR)
	if err != nil {
		return reviewThread{}, err
	}
	for _, t := range threads {
		if t.id == threadID {
			return t, nil
		}
	}
	return reviewThread{}, fmt.Errorf("no review thread with ID %s", threadID)
}

func cloudResolveThread(ctx context.Context, threadID string) error {
	ref, err := safegit.ParseCloudThreadRef(threadID)
	if err != nil {
		return err
	}
	_, err = cloudRead(ctx, ref.ChangeArgs("resolve")...)
	return err
}
