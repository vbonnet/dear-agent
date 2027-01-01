package safegit

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// GitHub shows whether a review thread is resolved only through GraphQL. A
// Claude Code cloud session refuses GraphQL and offers a route of its own that
// lists each thread with the numbers of its comments. This file joins that list
// with the pull request's comments. The merge gate and resolve-review-threads
// both read threads through it, so neither can miss one that the other sees.

const cloudThreadPrefix = "rest/"

// CloudThreadRef names a review thread by its repository, its pull request and
// the comment that opens it, because the session cannot read GraphQL node IDs.
type CloudThreadRef struct {
	Repo      string // owner/name
	PR        int
	CommentID int64
}

// String returns the thread ID that the commands print and accept. A dot in the
// repository is written as a plus sign, which GitHub allows in no name, so the
// ID keeps to the characters of a node ID and needs no quoting in a shell.
func (r CloudThreadRef) String() string {
	return fmt.Sprintf("%s%s/%d/%d", cloudThreadPrefix, strings.ReplaceAll(r.Repo, ".", "+"), r.PR, r.CommentID)
}

// ParseCloudThreadRef reads an ID that String returned, and nothing else.
func ParseCloudThreadRef(id string) (CloudThreadRef, error) {
	parts := strings.Split(strings.TrimPrefix(id, cloudThreadPrefix), "/")
	if strings.HasPrefix(id, cloudThreadPrefix) && len(parts) == 4 {
		pr, prErr := strconv.Atoi(parts[2])
		comment, commentErr := strconv.ParseInt(parts[3], 10, 64)
		ref := CloudThreadRef{
			Repo:      strings.ReplaceAll(parts[0]+"/"+parts[1], "+", "."),
			PR:        pr,
			CommentID: comment,
		}
		if prErr == nil && commentErr == nil && ref.validate() == nil && ref.String() == id {
			return ref, nil
		}
	}
	return CloudThreadRef{}, fmt.Errorf(
		"%q is not a thread ID of this cloud session, which look like %s; list the threads here to get them",
		id, CloudThreadRef{Repo: "owner/name", PR: 1, CommentID: 2})
}

// ChangeArgs returns the `gh` arguments that resolve or unresolve the thread.
// The route checks nothing about the thread, so the caller has to.
func (r CloudThreadRef) ChangeArgs(action string) []string {
	return []string{"api", "-X", "POST", fmt.Sprintf("repos/%s/pulls/%d/ccr/comments/%d/%s", r.Repo, r.PR, r.CommentID, action)}
}

func (r CloudThreadRef) validate() error {
	owner, name, _ := strings.Cut(r.Repo, "/")
	for _, part := range []string{owner, name} {
		if part == "" || part == "." || part == ".." || strings.Trim(part, repoNameCharacters) != "" {
			return fmt.Errorf("repo must be owner/name, got %q", r.Repo)
		}
	}
	if r.PR < 1 || r.CommentID < 1 {
		return fmt.Errorf("pull request and comment must be positive numbers")
	}
	return nil
}

const repoNameCharacters = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_."

// CloudThread is one review thread with its comments, oldest first.
type CloudThread struct {
	Ref        CloudThreadRef
	IsResolved bool
	IsOutdated bool
	Path       string
	Comments   []CloudComment
	// Gap says why Comments may not be the whole thread, and is empty when it
	// is. The opening comment is always there. Whoever decides on the last
	// comment has to refuse a thread with a gap.
	Gap string
}

// CloudComment is one review comment. Author is empty when GitHub names none or
// its stand-in for a deleted account, since two of those need not be the same
// person. A bot's login loses REST's "[bot]" ending, which GraphQL leaves off.
type CloudComment struct {
	NodeID string
	Author string
	// AuthorType is what GitHub calls the author's kind of account, such as
	// "User" or "Bot", and is empty when Author is.
	AuthorType string
	Body       *string
	CreatedAt  string
	UpdatedAt  string
}

// CloudRead runs `gh` with args and returns what it prints. The caller supplies
// it because each command has its own rule on what an error may repeat.
type CloudRead func(ctx context.Context, args ...string) ([]byte, error)

type restComment struct {
	ID        int64     `json:"id"`
	NodeID    string    `json:"node_id"`
	Body      *string   `json:"body"`
	CreatedAt string    `json:"created_at"`
	UpdatedAt string    `json:"updated_at"`
	InReplyTo *int64    `json:"in_reply_to_id"`
	User      *restUser `json:"user"`
}

// root is the comment number that every comment of one thread shares.
func (c restComment) root() int64 {
	if c.InReplyTo != nil {
		return *c.InReplyTo
	}
	return c.ID
}

func (c restComment) cloudComment() CloudComment {
	out := CloudComment{NodeID: c.NodeID, Body: c.Body, CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt}
	if c.User != nil && c.User.Login != "" && c.User.Login != "ghost" {
		out.Author, out.AuthorType = c.User.Login, c.User.Type
		if c.User.Type == "Bot" {
			out.Author = strings.TrimSuffix(out.Author, "[bot]")
		}
	}
	return out
}

// ParseCloudComment reads the reply to a request that made one review comment.
func ParseCloudComment(raw []byte) (CloudComment, error) {
	var c restComment
	if err := json.Unmarshal(raw, &c); err != nil {
		return CloudComment{}, fmt.Errorf("parsing review comment: %w", err)
	}
	return c.cloudComment(), nil
}

type listedThread struct {
	Resolved   *bool   `json:"resolved"`
	Outdated   bool    `json:"outdated"`
	Path       string  `json:"path"`
	CommentIDs []int64 `json:"comment_ids"`
}

// CloudReviewThreads lists every review thread of a pull request. The threads
// and the comments come from two reads, so it fails when a comment that opens a
// thread is in only one of them, and marks a thread whose replies disagree.
func CloudReviewThreads(ctx context.Context, read CloudRead, repo string, prNum int) ([]CloudThread, error) {
	repoPath, err := escapedRepoPath(repo)
	if err != nil {
		return nil, err
	}
	pull := fmt.Sprintf("repos/%s/pulls/%d", repoPath, prNum)

	var listed []listedThread
	if err := readCloudJSON(ctx, read, &listed, "api", pull+"/ccr/review_threads"); err != nil {
		return nil, fmt.Errorf("listing review threads: %w", err)
	}
	if listed == nil {
		return nil, fmt.Errorf("listing review threads: reply has no list")
	}
	var pages [][]restComment
	if err := readCloudJSON(ctx, read, &pages, "api", "--paginate", "--slurp", pull+"/comments?per_page=100"); err != nil {
		return nil, fmt.Errorf("listing review comments: %w", err)
	}
	comments, err := joinPages(pages)
	if err != nil {
		return nil, fmt.Errorf("listing review comments: %w", err)
	}
	threads, err := joinCloudThreads(listed, comments, repo, prNum)
	if err != nil {
		return nil, fmt.Errorf("listing review threads: %w", err)
	}
	return threads, nil
}

func readCloudJSON(ctx context.Context, read CloudRead, out any, args ...string) error {
	data, err := read(ctx, args...)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("parsing reply: %w", err)
	}
	return nil
}

func joinCloudThreads(listed []listedThread, comments []restComment, repo string, prNum int) ([]CloudThread, error) {
	byID := make(map[int64]restComment, len(comments))
	inRoot := make(map[int64]int)
	for _, c := range comments {
		if c.ID < 1 {
			return nil, fmt.Errorf("a review comment has no number")
		}
		byID[c.ID] = c
		inRoot[c.root()]++
	}
	known := make(map[int64]bool)
	threads := make([]CloudThread, 0, len(listed))
	for i, l := range listed {
		if l.Resolved == nil {
			return nil, fmt.Errorf("thread #%d does not say whether it is resolved", i+1)
		}
		if len(l.CommentIDs) == 0 {
			return nil, fmt.Errorf("thread #%d names no comments", i+1)
		}
		first, ok := byID[l.CommentIDs[0]]
		if !ok {
			return nil, fmt.Errorf("comment %d opens a thread but is not among the comments", l.CommentIDs[0])
		}
		if _, ok := byID[first.root()]; ok && first.ID != first.root() {
			return nil, fmt.Errorf("comment %d opens a thread whose list leaves it out", first.root())
		}
		if known[first.root()] {
			return nil, fmt.Errorf("comment %d is in two threads", first.root())
		}
		known[first.root()] = true
		t := CloudThread{
			Ref:        CloudThreadRef{Repo: repo, PR: prNum, CommentID: first.ID},
			IsResolved: *l.Resolved, IsOutdated: l.Outdated, Path: l.Path,
		}
		t.Comments, t.Gap = joinCloudComments(l.CommentIDs, first.root(), byID)
		if t.Gap == "" && len(t.Comments) != inRoot[first.root()] {
			t.Gap = fmt.Sprintf("GitHub lists %d comments in this thread and %d in the pull request", len(t.Comments), inRoot[first.root()])
		}
		threads = append(threads, t)
	}
	for _, c := range comments {
		if !known[c.root()] {
			return nil, fmt.Errorf("comment %d is in a thread the list leaves out", c.ID)
		}
	}
	return threads, nil
}

// joinCloudComments looks up the comments of one thread. GitHub numbers them in
// the order they are made, so an ID that is not above the one before it means
// that the last in the list may not be the newest.
func joinCloudComments(ids []int64, root int64, byID map[int64]restComment) (comments []CloudComment, gap string) {
	previous := int64(0)
	for _, id := range ids {
		c, ok := byID[id]
		switch {
		case !ok:
			return comments, fmt.Sprintf("comment %d is not among the pull request's comments", id)
		case c.root() != root:
			return comments, fmt.Sprintf("comment %d answers another thread", id)
		case id <= previous:
			return comments, fmt.Sprintf("comment %d is listed out of order", id)
		}
		previous = id
		comments = append(comments, c.cloudComment())
	}
	return comments, ""
}

// restReviewThreads answers ListReviewThreads. The gate needs each thread's
// state and opening comment, which a gap never affects.
func restReviewThreads(ctx context.Context, prNum int, repo string) ([]ReviewThread, error) {
	cloud, err := CloudReviewThreads(ctx, readForGate, repo, prNum)
	if err != nil {
		return nil, err
	}
	threads := make([]ReviewThread, 0, len(cloud))
	for _, t := range cloud {
		thread := ReviewThread{
			ID: t.Ref.String(), IsResolved: t.IsResolved, IsOutdated: t.IsOutdated,
			Path: t.Path, Author: t.Comments[0].Author,
		}
		if body := t.Comments[0].Body; body != nil {
			thread.Body = *body
		}
		threads = append(threads, thread)
	}
	return threads, nil
}

func readForGate(ctx context.Context, args ...string) ([]byte, error) {
	cmd := promptDisabledGHCommandContext(ctx, args...)
	cmd.WaitDelay = mergeConfirmationCommandWaitDelay
	return runCommand(cmd)
}
