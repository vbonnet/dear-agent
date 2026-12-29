// REST answers to the review-thread operations, for sessions without GraphQL.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/vbonnet/dear-agent/internal/safegit"
)

// A Claude Code cloud session refuses GraphQL and offers routes of its own that
// list, resolve and reopen review threads. This file answers the operations the
// commands send with the same JSON GraphQL returns, so every evidence check
// runs unchanged and none can be weaker here than elsewhere.
//
// An operation without an answer is an error. That includes the paged history
// snapshot: the thread's whole history arrives as one page here, so the
// commands never need it.

// recentComments is how many comments the GraphQL queries ask for as a tail.
const recentComments = 20

func restAnswer(ctx context.Context, query string, variables map[string]any) ([]byte, error) {
	switch query {
	case listQuery:
		return restListAnswer(ctx, variables)
	case threadByIDQuery:
		t, err := restThread(ctx, variables["id"])
		if err != nil {
			return nil, err
		}
		return dataJSON("node", restThreadJSON(t))
	case threadCommentsQuery:
		return restHistoryAnswer(ctx, variables["id"])
	case replyMutation:
		return restReplyAnswer(ctx, variables["threadId"], variables["body"])
	case resolveMutation:
		return restMutationAnswer(ctx, "resolveReviewThread", "resolve", variables["threadId"])
	case unresolveMutation:
		return restMutationAnswer(ctx, "unresolveReviewThread", "unresolve", variables["threadId"])
	default:
		return nil, fmt.Errorf("this cloud session refuses GraphQL, and the operation has no REST form")
	}
}

func restListAnswer(ctx context.Context, variables map[string]any) ([]byte, error) {
	pr, ok := variables["pr"].(int)
	if !ok {
		return nil, fmt.Errorf("list review threads: no pull request number")
	}
	repo := fmt.Sprintf("%v/%v", variables["owner"], variables["repo"])
	threads, err := safegit.CloudReviewThreads(ctx, restRead, repo, pr)
	if err != nil {
		return nil, err
	}
	nodes := make([]any, 0, len(threads))
	for _, t := range threads {
		if t.Gap != "" {
			// With only its opening comment the thread reads as unanswered, and
			// resolve-all reads it again before it decides.
			t.Comments = t.Comments[:1]
		}
		nodes = append(nodes, restThreadJSON(t))
	}
	return dataJSON("repository", map[string]any{
		"pullRequest": map[string]any{"reviewThreads": map[string]any{"nodes": nodes}},
	})
}

// restHistoryAnswer returns every comment of a thread as the only page.
func restHistoryAnswer(ctx context.Context, threadID any) ([]byte, error) {
	t, err := restThread(ctx, threadID)
	if err != nil {
		return nil, err
	}
	return dataJSON("node", map[string]any{
		"id":       t.Ref.String(),
		"comments": map[string]any{"nodes": restCommentsJSON(t.Comments)},
	})
}

// restReplyAnswer posts a reply. The body goes through standard input, as it
// does for GraphQL, so neither a shell nor the process list sees it.
func restReplyAnswer(ctx context.Context, threadID, body any) ([]byte, error) {
	ref, err := safegit.ParseCloudThreadRef(fmt.Sprint(threadID))
	if err != nil {
		return nil, err
	}
	payload, err := json.Marshal(map[string]any{"body": body})
	if err != nil {
		return nil, fmt.Errorf("encode reply: %w", err)
	}
	path := fmt.Sprintf("repos/%s/pulls/%d/comments/%d/replies", ref.Repo, ref.PR, ref.CommentID)
	raw, err := runProvider(ctx, true, payload, "api", "-X", "POST", path, "--input", "-")
	if err != nil {
		return nil, err
	}
	reply, err := safegit.ParseCloudComment(raw)
	if err != nil {
		return nil, err
	}
	return dataJSON("addPullRequestReviewThreadReply", map[string]any{"comment": restCommentJSON(reply)})
}

// restMutationAnswer resolves or reopens a thread and reads it back, because
// the route does not return the thread. The read comes after the change, so it
// shows every comment that arrived before the change, and the caller reopens a
// thread whose last comment is not the one it checked.
func restMutationAnswer(ctx context.Context, field, action string, threadID any) ([]byte, error) {
	ref, err := safegit.ParseCloudThreadRef(fmt.Sprint(threadID))
	if err != nil {
		return nil, err
	}
	if err := restChangeThread(ctx, ref, action); err != nil {
		return nil, err
	}
	t, err := restThread(ctx, threadID)
	if err != nil {
		return nil, &unreadChangeError{action: action, cause: err}
	}
	return dataJSON(field, map[string]any{"thread": restThreadJSON(t)})
}

// unreadChangeError means that GitHub accepted a change and the read after it
// failed. A denial inside it is about that read, not about the change.
type unreadChangeError struct {
	action string
	cause  error
}

func (e *unreadChangeError) Error() string {
	return fmt.Sprintf("%s was accepted, but the thread could not be read back: %v", e.action, e.cause)
}

func (e *unreadChangeError) Unwrap() error { return e.cause }

func restChangeThread(ctx context.Context, ref safegit.CloudThreadRef, action string) error {
	path := fmt.Sprintf("repos/%s/pulls/%d/ccr/comments/%d/%s", ref.Repo, ref.PR, ref.CommentID, action)
	_, err := runProvider(ctx, false, nil, "api", "-X", "POST", path)
	return err
}

// reopenUnreadableThread reopens a thread after a resolution that nobody could
// check. A REST read fails while its two lists disagree, which is also how a
// comment looks that has just arrived, so the thread may not stay resolved. It
// returns what to tell the operator. GraphQL reports the thread in one answer,
// and there the thread stays as it is until someone inspects it.
func reopenUnreadableThread(ctx context.Context, threadID string, mutationErr error) string {
	accepted := matchesErrorType[*unreadChangeError](mutationErr)
	if !safegit.RESTOnlySession() || (isAccessDenied(mutationErr) && !accepted) {
		return ""
	}
	ref, err := safegit.ParseCloudThreadRef(threadID)
	if err == nil {
		err = restChangeThread(ctx, ref, "unresolve")
	}
	if err != nil {
		return fmt.Sprintf("; reopening it failed too, so it may be resolved without a check: %v", err)
	}
	return "; it was reopened, since a comment may have gone unread"
}

// restThread reads one whole thread, and fails when it may be missing a comment.
func restThread(ctx context.Context, threadID any) (safegit.CloudThread, error) {
	ref, err := safegit.ParseCloudThreadRef(fmt.Sprint(threadID))
	if err != nil {
		return safegit.CloudThread{}, err
	}
	threads, err := safegit.CloudReviewThreads(ctx, restRead, ref.Repo, ref.PR)
	if err != nil {
		return safegit.CloudThread{}, err
	}
	for _, t := range threads {
		if t.Ref != ref {
			continue
		}
		if t.Gap != "" {
			return safegit.CloudThread{}, fmt.Errorf("thread %s is incomplete, try again: %s", ref, t.Gap)
		}
		return t, nil
	}
	return safegit.CloudThread{}, fmt.Errorf("no review thread with ID %s", ref)
}

// restRead reads for safegit under this command's rule that an error repeats no
// comment text. Only the thread list carries none.
func restRead(ctx context.Context, args ...string) ([]byte, error) {
	sensitive := !strings.HasSuffix(args[len(args)-1], "/ccr/review_threads")
	return runProvider(ctx, sensitive, nil, args...)
}

func dataJSON(field string, value any) ([]byte, error) {
	return json.Marshal(map[string]any{"data": map[string]any{field: value}})
}

// restThreadJSON has the fields of every thread selection the commands use.
func restThreadJSON(t safegit.CloudThread) map[string]any {
	comments := restCommentsJSON(t.Comments)
	return map[string]any{
		"id":         t.Ref.String(),
		"isResolved": t.IsResolved,
		"isOutdated": t.IsOutdated,
		"path":       t.Path,
		"opening":    map[string]any{"totalCount": len(comments), "nodes": comments[:min(1, len(comments))]},
		"recent":     map[string]any{"nodes": comments[max(0, len(comments)-recentComments):]},
	}
}

func restCommentsJSON(comments []safegit.CloudComment) []any {
	out := make([]any, 0, len(comments))
	for _, c := range comments {
		out = append(out, restCommentJSON(c))
	}
	return out
}

// restCommentJSON puts the update time where GraphQL has the edit history, which
// REST does not report. Every edit moves that time, so a changed comment is
// still caught, except one edited and put back within the second it was last
// updated in. A comment without the time has no revision, and the commands
// refuse to act on it.
func restCommentJSON(c safegit.CloudComment) map[string]any {
	comment := map[string]any{
		"id":        c.NodeID,
		"author":    map[string]any{"login": c.Author},
		"body":      c.Body,
		"updatedAt": c.UpdatedAt,
	}
	if c.UpdatedAt != "" {
		revision := "updated-" + strings.ReplaceAll(c.UpdatedAt, ":", "-")
		comment["userContentEdits"] = map[string]any{
			"totalCount": 1, "nodes": []any{map[string]any{"id": revision}},
		}
	}
	return comment
}
