package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// cloudGHStateEnv turns the test binary into the gh of a cloud session: it
// keeps one pull request in the named file, answers REST and refuses the rest.
const cloudGHStateEnv = "RESOLVE_REVIEW_THREADS_CLOUD_GH_STATE"

type cloudGHComment struct {
	ID        int64
	Author    string
	Body      string
	UpdatedAt string
}

type cloudGHThread struct {
	Resolved bool
	Comments []cloudGHComment
	Unlisted bool // the thread list leaves out its last comment
	Headless bool // the comment list leaves out its first comment
}

type cloudGHState struct {
	Threads []cloudGHThread
	Calls   []string

	Refuse string // a call that ends with this gets a 403
	Drop   string // a call that ends with this takes effect but reports an error
	Garble string // a call that ends with this takes effect but answers half a JSON value
	// Late is added to the thread just before a call that ends with LateOn.
	Late   *cloudGHComment
	LateOn string
	// LateUnlisted keeps that comment out of the thread list.
	LateUnlisted bool
	// Edit replaces the comment with its ID after EditAfter reads of the comments.
	Edit      *cloudGHComment
	EditAfter int
	// Restless changes the thread's first comment after every read.
	Restless bool
	// Rival resolves a thread again right after it is reopened.
	Rival bool
	// BlindAfter makes every read fail once this change was asked for.
	BlindAfter string
}

func runCloudGH(statePath string, args []string) int {
	var state cloudGHState
	raw, err := os.ReadFile(statePath)
	if err == nil {
		err = json.Unmarshal(raw, &state)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	call := strings.Join(args, " ")
	state.Calls = append(state.Calls, call)
	var input struct{ Body string }
	if path, ok := strings.CutSuffix(call, " --input -"); ok {
		if err := json.NewDecoder(os.Stdin).Decode(&input); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		call = path
	}
	reply, ok := state.answer(call, input.Body)
	if raw, err = json.Marshal(state); err == nil {
		err = os.WriteFile(statePath, raw, 0o600)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if !ok {
		fmt.Fprintln(os.Stderr, "gh: Resource not accessible by integration (HTTP 403)")
		return 1
	}
	if state.Drop != "" && strings.HasSuffix(call, state.Drop) {
		fmt.Fprintln(os.Stderr, "connection reset")
		return 1
	}
	if state.Garble != "" && strings.HasSuffix(call, state.Garble) {
		reply = reply[:len(reply)/2]
	}
	_, _ = io.WriteString(os.Stdout, reply)
	return 0
}

func (s *cloudGHState) answer(call, body string) (reply string, ok bool) {
	if s.Refuse != "" && strings.HasSuffix(call, s.Refuse) {
		return "", false
	}
	const pull = "repos/o/r/pulls/7/"
	if s.BlindAfter != "" && slices.Contains(s.posts(), s.BlindAfter) && !strings.HasPrefix(call, "api -X POST ") {
		return "", false
	}
	switch call {
	case "api " + pull + "ccr/review_threads":
		return s.threadList(), true
	case "api --paginate --slurp " + pull + "comments?per_page=100":
		pages := s.commentPages()
		s.editAfterRead()
		return pages, true
	}
	action, isPost := strings.CutPrefix(call, "api -X POST "+pull)
	if !isPost {
		return "", false
	}
	for i := range s.Threads {
		t := &s.Threads[i]
		if s.Late != nil && strings.HasSuffix(call, s.LateOn) {
			t.Comments = append(t.Comments, *s.Late)
			t.Unlisted = s.LateUnlisted
			s.Late = nil
		}
		switch action {
		case fmt.Sprintf("ccr/comments/%d/resolve", t.Comments[0].ID):
			t.Resolved = true
			return "{}", true
		case fmt.Sprintf("ccr/comments/%d/unresolve", t.Comments[0].ID):
			t.Resolved = s.Rival
			return "{}", true
		case fmt.Sprintf("comments/%d/replies", t.Comments[0].ID):
			// The session signs a comment that does not end this way.
			if !strings.HasSuffix(body, cloudReplyEnding) {
				body += cloudReplyEnding
			}
			reply := cloudGHComment{ID: 100, Author: "author", Body: body}
			t.Comments = append(t.Comments, reply)
			return mustJSON(reply.json()), true
		}
	}
	return "", false
}

func (s *cloudGHState) editAfterRead() {
	if s.Restless {
		s.Threads[0].Comments[0].Body += "."
	}
	if s.Edit == nil {
		return
	}
	if s.EditAfter--; s.EditAfter > 0 {
		return
	}
	for _, t := range s.Threads {
		for i := range t.Comments {
			if t.Comments[i].ID == s.Edit.ID {
				t.Comments[i] = *s.Edit
			}
		}
	}
	s.Edit = nil
}

func (s *cloudGHState) threadList() string {
	list := make([]any, 0, len(s.Threads))
	for _, t := range s.Threads {
		var ids []int64
		for _, c := range t.Comments {
			ids = append(ids, c.ID)
		}
		if t.Unlisted {
			ids = ids[:len(ids)-1]
		}
		list = append(list, map[string]any{"resolved": t.Resolved, "path": "a.go", "comment_ids": ids})
	}
	return mustJSON(list)
}

func (s *cloudGHState) commentPages() string {
	page := []any{}
	for _, t := range s.Threads {
		for i, c := range t.Comments {
			comment := c.json()
			if i == 0 && t.Headless {
				continue
			}
			if i > 0 {
				comment["in_reply_to_id"] = t.Comments[0].ID
			}
			page = append(page, comment)
		}
	}
	return mustJSON([]any{page})
}

func (c cloudGHComment) json() map[string]any {
	kind := "User"
	if strings.HasSuffix(c.Author, "[bot]") {
		kind = "Bot"
	}
	updated := c.UpdatedAt
	switch updated {
	case "":
		updated = "2026-01-01T00:00:00Z"
	case "none":
		updated = ""
	}
	return map[string]any{
		"id": c.ID, "node_id": fmt.Sprintf("PRRC_%d", c.ID), "body": c.Body,
		"updated_at": updated, "user": map[string]any{"login": c.Author, "type": kind},
	}
}

func mustJSON(value any) string {
	raw, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return string(raw)
}

// cloudSession puts the cloud gh on PATH, runs one command against state, and
// returns the exit code, the output and what the pull request looks like after.
func cloudSession(t *testing.T, state cloudGHState, args ...string) (code int, out string, after cloudGHState) {
	t.Helper()
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.json")
	if err := os.WriteFile(statePath, []byte(mustJSON(state)), 0o600); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf("#!/bin/sh\n%s='%s' exec '%s' \"$@\"\n", cloudGHStateEnv, statePath, self)
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("CLAUDE_CODE_REMOTE", "true")
	provider := &sequencedProvider{t: t}
	code, stdout, stderr := provider.capture(func() int { return run(args) })
	raw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &after); err != nil {
		t.Fatal(err)
	}
	return code, stdout + stderr, after
}

func (s cloudGHState) posts() []string {
	var posts []string
	for _, call := range s.Calls {
		if path, ok := strings.CutPrefix(call, "api -X POST repos/o/r/pulls/7/"); ok {
			posts = append(posts, path)
		}
	}
	return posts
}

func answeredCloudThread(first int64) cloudGHThread {
	return cloudGHThread{Comments: []cloudGHComment{
		{ID: first, Author: "reviewer[bot]", Body: "fix this"},
		{ID: first + 1, Author: "author", Body: "fixed"},
	}}
}

func unansweredCloudThread(first int64) cloudGHThread {
	thread := answeredCloudThread(first)
	thread.Comments = append(thread.Comments, cloudGHComment{ID: first + 2, Author: "reviewer[bot]", Body: "not yet"})
	return thread
}

// longCloudThread has more comments than the tail that the commands look at, so
// its opening one is outside it. The author has the last word.
func longCloudThread() cloudGHThread {
	thread := answeredCloudThread(1)
	for id := int64(3); id <= 2*recentComments+4; id += 2 {
		thread.Comments = append(thread.Comments, answeredCloudThread(id).Comments...)
	}
	return thread
}

func TestCloudResolve(t *testing.T) {
	const thread = "rest/o/r/7/1"
	const resolve, unresolve = "ccr/comments/1/resolve", "ccr/comments/1/unresolve"
	unlisted := unansweredCloudThread(1)
	unlisted.Unlisted = true
	late := &cloudGHComment{ID: 9, Author: "reviewer[bot]", Body: "wait"}
	longUnanswered := longCloudThread()
	longUnanswered.Comments = append(longUnanswered.Comments, cloudGHComment{ID: 99, Author: "reviewer[bot]", Body: "not yet"})

	tests := []struct {
		name     string
		state    cloudGHState
		args     []string
		code     int
		posts    []string
		resolved bool
		want     string
	}{
		{"answered", cloudGHState{Threads: []cloudGHThread{answeredCloudThread(1)}},
			[]string{"resolve", thread}, 0, []string{resolve}, true, "resolved rest/o/r/7/1 (isResolved=true)"},
		{"unanswered", cloudGHState{Threads: []cloudGHThread{unansweredCloudThread(1)}},
			[]string{"resolve", thread}, 1, nil, false, "unanswered (last word: @reviewer)"},
		{"answered, longer than the tail", cloudGHState{Threads: []cloudGHThread{longCloudThread()}},
			[]string{"resolve", thread}, 0, []string{resolve}, true, "resolved rest/o/r/7/1 (isResolved=true)"},
		{"unanswered, longer than the tail", cloudGHState{Threads: []cloudGHThread{longUnanswered}},
			[]string{"resolve", thread}, 1, nil, false, "unanswered (last word: @reviewer)"},
		{"unanswered but forced", cloudGHState{Threads: []cloudGHThread{unansweredCloudThread(1)}},
			[]string{"resolve", thread, "--force"}, 0, []string{resolve}, true, "isResolved=true"},
		{"a comment the list leaves out", cloudGHState{Threads: []cloudGHThread{unlisted}},
			[]string{"resolve", thread}, 1, nil, false, "is incomplete, try again"},
		{"a comment that arrives just before the change", cloudGHState{Threads: []cloudGHThread{answeredCloudThread(1)}, Late: late, LateOn: resolve},
			[]string{"resolve", thread}, 1, []string{resolve, unresolve}, false, "last comment changed"},
		{"a late comment the list leaves out", cloudGHState{Threads: []cloudGHThread{answeredCloudThread(1)}, Late: late, LateOn: resolve, LateUnlisted: true},
			[]string{"resolve", thread}, 1, []string{resolve, unresolve}, false, "it was reopened"},
		{"a late comment the list leaves out, and a rival that resolves", cloudGHState{Threads: []cloudGHThread{answeredCloudThread(1)}, Late: late, LateOn: resolve, LateUnlisted: true, Rival: true},
			[]string{"resolve", thread}, 1, []string{resolve, unresolve}, true, "it is still resolved"},
		{"no way to check afterwards", cloudGHState{Threads: []cloudGHThread{answeredCloudThread(1)}, BlindAfter: resolve},
			[]string{"resolve", thread}, 1, []string{resolve, unresolve}, false, "it may still be resolved, since its state could not be read"},
		{"a late comment the list leaves out, after a reported failure", cloudGHState{Threads: []cloudGHThread{answeredCloudThread(1)}, Late: late, LateOn: resolve, LateUnlisted: true, Drop: "/1/resolve"},
			[]string{"resolve", thread}, 1, []string{resolve, unresolve}, false, "it was reopened"},
		{"no way to check afterwards, nor to reopen", cloudGHState{Threads: []cloudGHThread{answeredCloudThread(1)}, BlindAfter: resolve, Refuse: unresolve},
			[]string{"resolve", thread}, 1, []string{resolve, unresolve}, true, "reopening it failed too"},
		{"no way to check the reopening", cloudGHState{Threads: []cloudGHThread{answeredCloudThread(1)}, Late: late, LateOn: resolve, BlindAfter: unresolve},
			[]string{"resolve", thread}, 1, []string{resolve, unresolve}, false, "automatic reopen outcome could not be verified"},
		{"refused by GitHub with no way to check", cloudGHState{Threads: []cloudGHThread{answeredCloudThread(1)}, BlindAfter: resolve, Refuse: "/1/resolve"},
			[]string{"resolve", thread}, 1, []string{resolve}, false, "provider access denied"},
		{"refused by GitHub", cloudGHState{Threads: []cloudGHThread{answeredCloudThread(1)}, Refuse: resolve},
			[]string{"resolve", thread}, 1, []string{resolve}, false, "provider access denied"},
		{"applied but reported as failed", cloudGHState{Threads: []cloudGHThread{answeredCloudThread(1)}, Drop: resolve},
			[]string{"resolve", thread}, 0, []string{resolve}, true, "a fresh read independently found it resolved"},
		{"reopened", cloudGHState{Threads: []cloudGHThread{{Resolved: true, Comments: answeredCloudThread(1).Comments}}},
			[]string{"unresolve", thread}, 0, []string{unresolve}, false, "isResolved=false"},
		{"another thread's ID", cloudGHState{Threads: []cloudGHThread{answeredCloudThread(1)}},
			[]string{"resolve", "rest/o/r/7/2"}, 1, nil, false, "no review thread with ID rest/o/r/7/2"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			code, out, after := cloudSession(t, tc.state, tc.args...)
			if code != tc.code || !strings.Contains(out, tc.want) {
				t.Errorf("exit %d, want %d with %q; output:\n%s", code, tc.code, tc.want, out)
			}
			if posts := after.posts(); !slices.Equal(posts, tc.posts) {
				t.Errorf("changes = %q, want %q", posts, tc.posts)
			}
			if after.Threads[0].Resolved != tc.resolved {
				t.Errorf("resolved = %t, want %t", after.Threads[0].Resolved, tc.resolved)
			}
		})
	}
}

func TestCloudResolveRefusesGraphQLIDs(t *testing.T) {
	for _, command := range []string{"resolve", "unresolve"} {
		code, out, after := cloudSession(t, cloudGHState{}, command, "PRRT_kwDOabc")
		if code == 0 || !strings.Contains(out, "not a thread ID of this cloud session") || len(after.Calls) != 0 {
			t.Errorf("%s: exit %d, calls %q, want the ID refused before any call; output:\n%s", command, code, after.Calls, out)
		}
	}
}

func TestCloudResolveAll(t *testing.T) {
	done := answeredCloudThread(1)
	done.Resolved = true
	state := cloudGHState{Threads: []cloudGHThread{done, unansweredCloudThread(10), answeredCloudThread(20)}}
	code, out, after := cloudSession(t, state, "resolve-all", "o", "r", "7")
	if code != 1 || !strings.Contains(out, "resolved 1 thread(s), refused 1, skipped 0") {
		t.Errorf("exit %d, want 1 with one resolved and one refused; output:\n%s", code, out)
	}
	if posts := after.posts(); !slices.Equal(posts, []string{"ccr/comments/20/resolve"}) {
		t.Errorf("changes = %q, want only the answered thread resolved", posts)
	}

	code, out, _ = cloudSession(t, state, "list", "o", "r", "7")
	if code != 0 || strings.Count(out, "\n") != 2 ||
		!strings.Contains(out, `"id":"rest/o/r/7/10"`) || !strings.Contains(out, `"author":"reviewer"`) {
		t.Errorf("exit %d, want the two open threads with IDs and GraphQL logins; output:\n%s", code, out)
	}
	code, out, after = cloudSession(t, state, "list-all", "o", "r", "7")
	if code != 0 || strings.Count(out, "\n") != 3 || len(after.posts()) != 0 ||
		!strings.Contains(out, `"id":"rest/o/r/7/1","isResolved":true`) || strings.Count(out, `"isResolved":false`) != 2 {
		t.Errorf("exit %d, changes %q, want all three threads with their state; output:\n%s", code, after.posts(), out)
	}
}

// A thread whose comments are in doubt may not drop out of a sweep, or the
// sweep would report that nothing is left.
func TestCloudResolveAllKeepsAnIncompleteThread(t *testing.T) {
	unlisted := answeredCloudThread(1)
	unlisted.Unlisted = true
	state := cloudGHState{Threads: []cloudGHThread{unlisted}}
	for _, args := range [][]string{{"resolve-all", "o", "r", "7"}, {"resolve-all", "o", "r", "7", "reviewer"}} {
		code, out, after := cloudSession(t, state, args...)
		if code == 0 || len(after.posts()) != 0 || !strings.Contains(out, "is incomplete, try again") {
			t.Errorf("%q: exit %d, changes %q, want the sweep stopped; output:\n%s", args, code, after.posts(), out)
		}
	}
	code, out, _ := cloudSession(t, state, "list", "o", "r", "7")
	if code != 0 || !strings.Contains(out, `"author":"reviewer"`) || !strings.Contains(out, `"answered":false`) {
		t.Errorf("exit %d, want the thread listed as unanswered; output:\n%s", code, out)
	}
}

func replyFile(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "reply")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCloudReplyResolve(t *testing.T) {
	const reply, resolve, unresolve = "comments/1/replies --input -", "ccr/comments/1/resolve", "ccr/comments/1/unresolve"
	const text = "Fixed in `abc123`; see $(id) and \"quotes\"."
	const body = text + cloudReplyEnding
	late := &cloudGHComment{ID: 9, Author: "reviewer[bot]", Body: "one more thing"}

	tests := []struct {
		name     string
		change   func(*cloudGHState)
		code     int
		posts    []string
		resolved bool
		want     string
	}{
		{"answers and resolves", func(*cloudGHState) {}, 0, []string{reply, resolve}, true, "resolved rest/o/r/7/1"},
		{"a comment that arrives just before the reply",
			func(s *cloudGHState) { s.Late, s.LateOn = late, "comments/1/replies" },
			1, []string{reply}, false, "arrived between the original read and the posted reply"},
		{"a comment that arrives just before the resolution",
			func(s *cloudGHState) {
				s.Late, s.LateOn = &cloudGHComment{ID: 109, Author: "reviewer[bot]", Body: "one more thing"}, resolve
			},
			1, []string{reply, resolve, unresolve}, false, "last comment changed"},
		{"a reply that lands but reports an error",
			func(s *cloudGHState) { s.Drop = "comments/1/replies" },
			0, []string{reply, resolve}, true, "resolved rest/o/r/7/1"},
		{"a reply that lands but is answered with broken JSON",
			func(s *cloudGHState) { s.Garble = "comments/1/replies" },
			0, []string{reply, resolve}, true, "resolved rest/o/r/7/1"},
		{"broken JSON, with a comment that arrives just before the reply",
			func(s *cloudGHState) {
				s.Garble, s.Late, s.LateOn = "comments/1/replies", late, "comments/1/replies"
			},
			1, []string{reply}, false, "no reply was adopted, receipted, or resolved"},
		{"a refused reply",
			func(s *cloudGHState) { s.Refuse = "comments/1/replies" },
			1, []string{reply}, false, "provider access denied"},
		{"a comment without an update time",
			func(s *cloudGHState) { s.Threads[0].Comments[0].UpdatedAt = "none" },
			1, nil, false, "omitted the current tail update timestamp; nothing was posted"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			state := cloudGHState{Threads: []cloudGHThread{{Comments: []cloudGHComment{{ID: 1, Author: "reviewer[bot]", Body: "fix this"}}}}}
			tc.change(&state)
			code, out, after := cloudSession(t, state, "reply-resolve", "rest/o/r/7/1", "--body-file", replyFile(t, text+"\n"))
			if code != tc.code || !strings.Contains(out, tc.want) {
				t.Errorf("exit %d, want %d with %q; output:\n%s", code, tc.code, tc.want, out)
			}
			if strings.Contains(out, "abc123") {
				t.Errorf("output repeats the reply:\n%s", out)
			}
			if posts := after.posts(); !slices.Equal(posts, tc.posts) {
				t.Errorf("changes = %q, want %q", posts, tc.posts)
			}
			if after.Threads[0].Resolved != tc.resolved {
				t.Errorf("resolved = %t, want %t", after.Threads[0].Resolved, tc.resolved)
			}
			for _, c := range after.Threads[0].Comments {
				if c.ID == 100 && c.Body != body {
					t.Errorf("GitHub got %q, want the exact bytes %q", c.Body, body)
				}
			}
		})
	}
}

// The history takes several requests to read, so an edit can fall between them.
func TestCloudReplyResolveSettlesTheHistory(t *testing.T) {
	const text = "Fixed."
	thread := unansweredCloudThread(1)
	thread.Comments = append(thread.Comments, cloudGHComment{ID: 4, Author: "reviewer[bot]", Body: "see above"})
	for _, tc := range []struct {
		name  string
		state cloudGHState
		want  string
	}{
		// The second read of the comments is the first one of the history.
		{"an earlier answer edited into this reply", cloudGHState{
			Edit: &cloudGHComment{ID: 2, Author: "author", Body: text + cloudReplyEnding}, EditAfter: 2,
		}, "your earlier reply is already on thread"},
		{"a thread that never settles", cloudGHState{Restless: true}, "changed during each of 4 reads"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.state.Threads = []cloudGHThread{{Comments: slices.Clone(thread.Comments)}}
			code, out, after := cloudSession(t, tc.state, "reply-resolve", "rest/o/r/7/1", "--body-file", replyFile(t, text))
			if code == 0 || len(after.posts()) != 0 || !strings.Contains(out, tc.want) {
				t.Errorf("exit %d, changes %q, want nothing posted and %q; output:\n%s", code, after.posts(), tc.want, out)
			}
		})
	}
}

func TestLoadSessionReplyBody(t *testing.T) {
	long := strings.Repeat("x", maxReplyBodyCharacters)
	crlfEnding := strings.ReplaceAll(cloudReplyEnding, "\n", "\r\n")
	tests := []struct{ name, source, elsewhere, cloud string }{
		{"plain", "Fixed.", "Fixed.", "Fixed." + cloudReplyEnding},
		{"line break at the end", "Fixed.\r\n", "Fixed.\r\n", "Fixed." + cloudReplyEnding},
		{"already signed", "Fixed." + cloudReplyEnding + "\n", "Fixed." + cloudReplyEnding + "\n", "Fixed." + cloudReplyEnding},
		{"already signed, with CRLF line breaks", "One.\r\nTwo." + crlfEnding, "One.\r\nTwo." + crlfEnding, "One.\r\nTwo." + cloudReplyEnding},
		{"nothing but the signature", cloudReplyEnding, cloudReplyEnding, ""},
		{"nothing but the signature, with CRLF line breaks", crlfEnding, crlfEnding, ""},
		{"no room for the signature", long, long, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			file := replyFile(t, tc.source)
			for session, want := range map[string]string{"": tc.elsewhere, "true": tc.cloud} {
				t.Setenv("CLAUDE_CODE_REMOTE", session)
				if got, err := loadSessionReplyBody(file, nil); got != want || (err == nil) != (want != "") {
					t.Errorf("cloud session %q: %.80q, %v, want %.80q", session, got, err, want)
				}
			}
		})
	}
}

// A resolution that fails after the reply is posted finishes later through the
// receipt, unless someone edits a comment in between.
func TestCloudContinueResolve(t *testing.T) {
	const body = "Fixed."
	file := replyFile(t, body)
	state := cloudGHState{
		Threads: []cloudGHThread{{Comments: []cloudGHComment{{ID: 1, Author: "reviewer[bot]", Body: "fix this"}}}},
		Refuse:  "ccr/comments/1/resolve",
	}
	code, out, after := cloudSession(t, state, "reply-resolve", "rest/o/r/7/1", "--body-file", file)
	receipt := regexp.MustCompile(`[\w-]{100,}\.[\w-]{43}`).FindString(out)
	if code == 0 || receipt == "" {
		t.Fatalf("exit %d, want a failure with a receipt; output:\n%s", code, out)
	}
	after.Refuse, after.Calls = "", nil

	edited := after
	edited.Threads = []cloudGHThread{{Comments: slices.Clone(after.Threads[0].Comments)}}
	edited.Threads[0].Comments[0].UpdatedAt = "2026-01-02T00:00:00Z"
	if code, out, end := cloudSession(t, edited, "continue-resolve", receipt, "--body-file", file); code == 0 || len(end.posts()) != 0 ||
		!strings.Contains(out, "update timestamp changed") {
		t.Errorf("exit %d, changes %q, want an edited comment to void the receipt; output:\n%s", code, end.posts(), out)
	}
	code, out, end := cloudSession(t, after, "continue-resolve", receipt, "--body-file", file)
	if code != 0 || !end.Threads[0].Resolved || !slices.Equal(end.posts(), []string{"ccr/comments/1/resolve"}) {
		t.Errorf("exit %d, changes %q, want only the resolution; output:\n%s", code, end.posts(), out)
	}
}

func TestCloudRefusesAThreadWithoutItsOpeningComment(t *testing.T) {
	headless := answeredCloudThread(1)
	headless.Headless = true
	state := cloudGHState{Threads: []cloudGHThread{headless, answeredCloudThread(10)}}
	for _, args := range [][]string{
		{"list", "o", "r", "7"}, {"list-all", "o", "r", "7"},
		{"resolve-all", "o", "r", "7"}, {"resolve", "rest/o/r/7/1"},
	} {
		code, out, after := cloudSession(t, state, args...)
		if code == 0 || len(after.posts()) != 0 || !strings.Contains(out, "comment 1 opens a thread but is not among the comments") {
			t.Errorf("%q: exit %d, changes %q, want a failure and no change; output:\n%s", args, code, after.posts(), out)
		}
	}
}

func TestRESTErrorsRepeatNoCommentText(t *testing.T) {
	state := cloudGHState{Threads: []cloudGHThread{answeredCloudThread(1)}, Refuse: "comments?per_page=100"}
	code, out, _ := cloudSession(t, state, "resolve", "rest/o/r/7/1")
	if code == 0 || !strings.Contains(out, "provider diagnostics suppressed") || strings.Contains(out, "HTTP 403") {
		t.Errorf("exit %d, want a failure without gh's own words; output:\n%s", code, out)
	}
}

func TestRESTAnswerRefusesUnknownOperations(t *testing.T) {
	if out, err := restAnswer(context.Background(), "query { viewer { login } }", nil); err == nil {
		t.Fatalf("restAnswer() = %s, want an error", out)
	}
}
