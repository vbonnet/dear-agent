package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/vbonnet/dear-agent/internal/mergeloop"
	"github.com/vbonnet/dear-agent/internal/safegit"
)

// ---- gh-backed PR lister ----

type requiredCheckProjector func(context.Context, int, string) ([]safegit.RequiredCheck, error)

// changedFilesFetcher returns every path a pull request touches, counting both
// sides of a rename or copy, and whether the provider capped the list.
type changedFilesFetcher func(ctx context.Context, pr int, repo string) (files []string, truncated bool, err error)

type ghLister struct {
	project requiredCheckProjector
	files   changedFilesFetcher
}

// ghPR mirrors the gh pr list --json schema we request.
type ghPR struct {
	Number           int    `json:"number"`
	Title            string `json:"title"`
	HeadRefName      string `json:"headRefName"`
	HeadRefOid       string `json:"headRefOid"`
	BaseRefName      string `json:"baseRefName"`
	IsDraft          bool   `json:"isDraft"`
	Mergeable        string `json:"mergeable"`
	MergeStateStatus string `json:"mergeStateStatus"`
	ReviewDecision   string `json:"reviewDecision"`
	Labels           []struct {
		Name string `json:"name"`
	} `json:"labels"`
	Author struct {
		Login string `json:"login"`
	} `json:"author"`
	IsCrossRepository bool `json:"isCrossRepository"`

	// unread says why only the list's own fields are known. Labels, merge state
	// and reviews are then missing, so the pull request has to wait.
	unread string
}

// dependabotLogin is how `gh pr list` names Dependabot.
const dependabotLogin = "app/dependabot"

// restChangedFileCap is the most files GitHub's REST pull-request files
// endpoint returns, however it is paginated. A list of this size may be
// incomplete.
const restChangedFileCap = 3000

// listOpenPRs returns every open PR up to maxOpen+1.
func listOpenPRs(ctx context.Context, repo string, maxOpen int) ([]ghPR, error) {
	if safegit.RESTOnlySession() {
		return cloudOpenPRs(ctx, repo, maxOpen)
	}
	args := []string{
		"pr", "list", "--state", "open",
		"--json", "number,title,headRefName,headRefOid,baseRefName,isDraft,mergeable,mergeStateStatus,reviewDecision,labels,author,isCrossRepository",
		"--limit", strconv.Itoa(maxOpen + 1),
	}
	if repo != "" {
		args = append(args, "--repo", repo)
	}
	out, err := ghJSON(ctx, 60*time.Second, args)
	if err != nil {
		return nil, err
	}
	var listed []ghPR
	if err := json.Unmarshal(out, &listed); err != nil {
		return nil, fmt.Errorf("parsing gh pr list: %w", err)
	}
	return listed, nil
}

func (g *ghLister) ListOpen(ctx context.Context, repo string, maxOpen int) ([]mergeloop.PR, error) {
	listed, err := listOpenPRs(ctx, repo, maxOpen)
	if err != nil {
		return nil, err
	}
	// Backpressure counts every open PR, so decide overflow before filtering
	// by author: dropping strangers' PRs first could bring the count under the
	// cap and let the tick act. Above the cap the driver acts on nothing, so
	// these metadata-only entries only carry the count.
	if len(listed) > maxOpen {
		prs := make([]mergeloop.PR, 0, len(listed))
		for _, r := range listed {
			prs = append(prs, toPR(r, nil))
		}
		return prs, nil
	}
	raw, err := mergeCandidates(ctx, repo, listed)
	if err != nil {
		return nil, err
	}
	prs := make([]mergeloop.PR, 0, len(raw))
	project := g.project
	if project == nil {
		project = safegit.ProjectRequiredChecks
	}
	fetchFiles := g.files
	if fetchFiles == nil {
		fetchFiles = ghChangedFiles
	}
	for _, r := range raw {
		pr := toPR(r, nil)
		if r.unread != "" {
			pr.ChangedFilesError, pr.CheckProjectionError = r.unread, r.unread
			prs = append(prs, pr)
			continue
		}
		files, truncated, err := fetchFiles(ctx, r.Number, repo)
		if err != nil {
			if ctx.Err() != nil {
				return nil, fmt.Errorf("listing changed files for PR #%d: %w", r.Number, ctx.Err())
			}
			pr.ChangedFilesError = fmt.Sprintf("listing changed files: %v", err)
		}
		pr.ChangedFiles = files
		pr.ChangedFilesTruncated = truncated
		projectionCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
		required, err := project(projectionCtx, r.Number, repo)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return nil, fmt.Errorf("resolving effective required checks for PR #%d: %w", r.Number, ctx.Err())
			}
			pr.CheckProjectionError = fmt.Sprintf("resolving effective required checks: %v", err)
			prs = append(prs, pr)
			continue
		}
		checks, err := mergeLoopChecks(required)
		if err != nil {
			pr.CheckProjectionError = fmt.Sprintf("normalizing effective required checks: %v", err)
			prs = append(prs, pr)
			continue
		}
		pr.Checks = checks
		prs = append(prs, pr)
	}
	return prs, nil
}

// mergeCandidates keeps the PRs by trusted authors that target the default
// branch. A PR stacked on another one waits until it does: the other PR's
// branch has no required checks, can be force-pushed at any moment, and would
// absorb the change.
func mergeCandidates(ctx context.Context, repo string, listed []ghPR) ([]ghPR, error) {
	if len(listed) == 0 {
		return nil, nil
	}
	target, err := defaultBranch(ctx, repo)
	if err != nil {
		return nil, err
	}
	kept := make([]ghPR, 0, len(listed))
	for _, r := range listed {
		if r.BaseRefName == target && safegit.TrustedPRAuthor(repo, r.Author.Login, r.IsCrossRepository) {
			kept = append(kept, r)
		}
	}
	return kept, nil
}

func defaultBranch(ctx context.Context, repo string) (string, error) {
	if repo == "" {
		repo = "{owner}/{repo}" // gh fills in the current directory's repository
	}
	out, err := ghJSON(ctx, 60*time.Second, []string{"api", "repos/" + repo, "--jq", ".default_branch"})
	if err != nil {
		return "", fmt.Errorf("reading the default branch: %w", err)
	}
	branch := strings.TrimSpace(string(out))
	if branch == "" {
		return "", errors.New("reading the default branch: GitHub returned none")
	}
	return branch, nil
}

func toPR(r ghPR, required []mergeloop.Check) mergeloop.PR {
	pr := mergeloop.PR{
		Number:           r.Number,
		Title:            r.Title,
		HeadRefName:      r.HeadRefName,
		HeadSHA:          r.HeadRefOid,
		BaseRefName:      r.BaseRefName,
		IsDraft:          r.IsDraft,
		FromDependabot:   r.Author.Login == dependabotLogin,
		Mergeable:        r.Mergeable,
		MergeStateStatus: r.MergeStateStatus,
		ReviewDecision:   r.ReviewDecision,
		Checks:           append([]mergeloop.Check(nil), required...),
	}
	for _, l := range r.Labels {
		pr.Labels = append(pr.Labels, l.Name)
	}
	return pr
}

// restChangedFile mirrors the fields of GitHub's REST pull-request files
// endpoint that classification needs.
type restChangedFile struct {
	Filename         string `json:"filename"`
	PreviousFilename string `json:"previous_filename"`
}

// ghChangedFiles lists a pull request's changed files through the REST API.
//
// `gh pr list --json files` reports a renamed file by its destination path
// alone, so a PR that moved a file out of a sensitive directory showed only
// the new, unprotected path and could classify green. The REST endpoint
// carries `previous_filename`, and both sides are returned, the same contract
// cmd/changed-paths keeps for CI path scoping.
func ghChangedFiles(ctx context.Context, pr int, repo string) ([]string, bool, error) {
	if repo == "" {
		return nil, false, fmt.Errorf("repository is required to list changed files")
	}
	args := []string{"api", "--paginate", "--slurp", fmt.Sprintf("repos/%s/pulls/%d/files?per_page=100", repo, pr)}
	out, err := ghJSON(ctx, 60*time.Second, args)
	if err != nil {
		return nil, false, err
	}
	var pages [][]restChangedFile
	if err := json.Unmarshal(out, &pages); err != nil {
		return nil, false, fmt.Errorf("parsing changed files: %w", err)
	}
	return flattenChangedFiles(pages)
}

// flattenChangedFiles returns every path on either side of each change and
// whether the list reached the provider's cap.
func flattenChangedFiles(pages [][]restChangedFile) ([]string, bool, error) {
	if len(pages) == 0 {
		return nil, false, errors.New("changed-file reply has no pages")
	}
	var paths []string
	count := 0
	for i, page := range pages {
		if page == nil {
			return nil, false, fmt.Errorf("changed-file page %d has no list", i+1)
		}
		for _, f := range page {
			count++
			if f.Filename == "" {
				return nil, false, fmt.Errorf("changed file %d has no filename", count)
			}
			paths = append(paths, f.Filename)
			if f.PreviousFilename != "" && f.PreviousFilename != f.Filename {
				paths = append(paths, f.PreviousFilename)
			}
		}
	}
	return paths, count >= restChangedFileCap, nil
}

func mergeLoopChecks(effective []safegit.RequiredCheck) ([]mergeloop.Check, error) {
	checks := make([]mergeloop.Check, 0, len(effective))
	for _, check := range effective {
		var verdict mergeloop.CheckVerdict
		switch check.Status {
		case safegit.RequiredCheckPassing:
			verdict = mergeloop.CheckPass
		case safegit.RequiredCheckPending:
			verdict = mergeloop.CheckPending
		case safegit.RequiredCheckFailing:
			verdict = mergeloop.CheckFail
		default:
			return nil, fmt.Errorf("unknown safegit required-check status %d for %q", check.Status, check.Name)
		}
		checks = append(checks, mergeloop.Check{Name: check.Name, Verdict: verdict, Required: true})
	}
	return checks, nil
}

func ghJSON(ctx context.Context, timeout time.Duration, args []string) ([]byte, error) {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, "gh", args...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		// Build a label from at most the first two args; slicing args[:2]
		// unconditionally would panic when fewer than two were passed.
		label := strings.Join(args, " ")
		if len(args) > 2 {
			label = strings.Join(args[:2], " ")
		}
		if cctx.Err() != nil {
			return nil, fmt.Errorf("gh %s timed out", label)
		}
		return nil, fmt.Errorf("gh %s: %w (%s)", label, err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

// ---- safe-rebase backed rebaser ----

type safeRebaser struct{ dryRun bool }

func (s *safeRebaser) Rebase(ctx context.Context, repo string, pr int) error {
	_, err := s.RebaseHead(ctx, repo, pr)
	return err
}

func (s *safeRebaser) RebaseHead(ctx context.Context, repo string, pr int) (string, error) {
	if s.dryRun {
		fmt.Printf("  [dry-run] would rebase PR #%d\n", pr)
		return "", nil
	}
	// Rebase only through safe-rebase's PR mode, which carries the head SHA it
	// read as the expected head and refuses forks, protected heads and
	// conflicts. There is deliberately no raw `gh pr update-branch` fallback:
	// it rebased whatever head was current, unguarded.
	path, err := exec.LookPath("safe-rebase")
	if err != nil {
		return "", fmt.Errorf("safe-rebase not installed (go install ./cmd/safe-rebase): %w", err)
	}
	var output stderrCapture
	err = runWithOutput(ctx, 90*time.Second, os.Stderr, &output, path, safeRebaseArgs(repo, pr)...)
	head := strings.TrimSpace(string(output.buf))
	if output.truncated || (len(head) != 40 && len(head) != 64) || strings.Trim(head, "0123456789abcdef") != "" {
		head = ""
	}
	return head, err
}

// safeRebaseArgs is mergeloop's invocation contract with safe-rebase's PR
// mode (cmd/safe-rebase, SAFE-REBASE-06).
func safeRebaseArgs(repo string, pr int) []string {
	return []string{"--pr", strconv.Itoa(pr), "--repo", repo}
}

// ---- safe-merge backed merger ----

type safeMerger struct{ dryRun bool }

func (s *safeMerger) Merge(ctx context.Context, repo string, pr mergeloop.PR) error {
	if pr.HeadSHA == "" {
		return fmt.Errorf("%w: PR #%d was listed without its head commit", mergeloop.ErrMergeNotStarted, pr.Number)
	}
	if pr.BaseRefName == "" {
		return fmt.Errorf("%w: PR #%d was listed without its target branch", mergeloop.ErrMergeNotStarted, pr.Number)
	}
	err := safegit.SafeMergeContext(ctx, safegit.MergeConfig{
		PRNumber:     pr.Number,
		Repo:         repo,
		DryRun:       s.dryRun,
		ExpectedHead: pr.HeadSHA,
		ExpectedBase: pr.BaseRefName,
	})
	return classifyMergeError(err)
}

// classifyMergeError maps a safe-merge failure onto the driver's sentinels.
// ErrMergeNotRequested and ErrBranchUpdateRequested both establish that
// no merge command ran. A soft gate or a persona's block among those becomes
// ErrNotReady. Other failures carrying either marker become ErrMergeNotStarted.
// An unmarked failure uses up the tick's merge whatever its wording, since a
// confirmation that times out with "merge is pending" follows a request
// GitHub may still carry out (MLC-23).
func classifyMergeError(err error) error {
	if err == nil {
		return nil
	}
	if !errors.Is(err, safegit.ErrMergeNotRequested) && !errors.Is(err, safegit.ErrBranchUpdateRequested) {
		return err
	}
	if errors.Is(err, safegit.ErrPersonaGate) || isSoftMergeError(err) {
		return fmt.Errorf("%w: %w", mergeloop.ErrNotReady, err)
	}
	return fmt.Errorf("%w: %w", mergeloop.ErrMergeNotStarted, err)
}

// isSoftMergeError reports whether a safe-merge failure is a transient gate
// (soak window, bot review, unresolved threads, pending checks) — meaning
// "wait and retry" rather than a hard error to surface.
func isSoftMergeError(err error) bool {
	msg := strings.ToLower(err.Error())
	for _, soft := range []string{"soak", "review bot", "unresolved", "pending", "not posted", "still running", "not ready"} {
		if strings.Contains(msg, soft) {
			return true
		}
	}
	return false
}

// ---- AGM-backed agent spawner ----

type agmSpawner struct {
	dryRun  bool
	enabled bool
	harness string
	model   string
}

func (a *agmSpawner) ActiveSession(ctx context.Context, _ string, pr int) (bool, error) {
	// Any failure is returned, never read as "no session": an unknown
	// inventory must defer spawning rather than risk a duplicate worker.
	return activeSessionInInventory(ctx, runAGMSessionPage, mergeloop.SessionName(pr))
}

// agmSessionPageSize is agm session list's largest page (its --limit cap).
const agmSessionPageSize = 1000

// agmMaxSessionPages bounds the walk so a misbehaving agm that always returns
// full pages cannot keep a tick busy forever; hitting it is an error.
const agmMaxSessionPages = 50

// sessionPageFunc returns one `agm session list` JSON page at offset.
type sessionPageFunc func(ctx context.Context, offset int) ([]byte, error)

func runAGMSessionPage(ctx context.Context, offset int) ([]byte, error) {
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, "agm", "session", "list", "--all", "--stable-order",
		"--output", "json", "--limit", strconv.Itoa(agmSessionPageSize), "--offset", strconv.Itoa(offset))
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	return stdout.Bytes(), nil
}

// activeSessionInInventory reports whether want is a non-terminal session,
// reading every page. agm's "total" counts only the returned page, so a full
// page is the only sign that more may follow; the walk stops at a short page.
func activeSessionInInventory(ctx context.Context, page sessionPageFunc, want string) (bool, error) {
	for n := range agmMaxSessionPages {
		offset := n * agmSessionPageSize
		data, err := page(ctx, offset)
		if err != nil {
			return false, fmt.Errorf("agm session list (offset %d): %w", offset, err)
		}
		sessions, err := decodeSessionPage(data)
		if err != nil {
			return false, err
		}
		for _, s := range sessions {
			if s.Name == want && !isTerminalStatus(s.Status) {
				return true, nil
			}
		}
		if len(sessions) < agmSessionPageSize {
			return false, nil
		}
	}
	return false, fmt.Errorf("agm session list: more than %d pages; inventory treated as unknown", agmMaxSessionPages)
}

type agmSessionRow struct {
	Name   string `json:"name"`
	Status string `json:"status"`
}

// agmSessionList is the envelope `agm session list --output json` prints
// (agm/internal/ops.ListSessionsResult). Sessions is a pointer so a payload
// without the field is distinguishable from an empty page.
type agmSessionList struct {
	Sessions *[]agmSessionRow `json:"sessions"`
}

// decodeSessionPage decodes one page. A malformed or field-less payload is an
// error, never an empty inventory.
func decodeSessionPage(data []byte) ([]agmSessionRow, error) {
	var list agmSessionList
	if err := json.Unmarshal(bytes.TrimSpace(data), &list); err != nil {
		return nil, fmt.Errorf("decode agm session list: %w", err)
	}
	if list.Sessions == nil {
		return nil, errors.New("decode agm session list: payload has no sessions field")
	}
	return *list.Sessions, nil
}

func isTerminalStatus(s string) bool {
	switch strings.ToLower(s) {
	case "stopped", "archived", "completed", "failed", "killed":
		return true
	}
	return false
}

func (a *agmSpawner) Spawn(ctx context.Context, req mergeloop.AgentRequest) (string, error) {
	if a.dryRun {
		fmt.Printf("  [dry-run] would spawn agent %s (%s) for PR #%d\n", req.SessionName, req.Kind, req.PRNumber)
		return req.SessionName, nil
	}
	if !a.enabled {
		// Defer-don't-block: the agent-fix path is wired but gated until the
		// host dispatch substrate + auth (ce-cd14 / ce-m3ya) land.
		return "", fmt.Errorf("agent spawning disabled (pass --enable-agents): %w", mergeloop.ErrSpawnUnavailable)
	}
	workspace := os.Getenv("WORKSPACE")
	if workspace == "" {
		workspace = "oss"
	}
	cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	args := mergeloop.BuildSessionNewArgs(req, workspace, mergeloop.SpawnRoute{
		Harness: a.harness,
		Model:   a.model,
	})
	// #nosec G204 G702 -- arguments are passed as exec argv, never interpreted
	// by a shell; the agm binary name is a constant.
	cmd := exec.CommandContext(cctx, "agm", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("agm session new: %w (%s)", err, strings.TrimSpace(stderr.String()))
	}
	return req.SessionName, nil
}

// ---- shared helpers ----

func runWithOutput(ctx context.Context, timeout time.Duration, log, output io.Writer, name string, args ...string) error {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, name, args...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "SAFE_REBASE_PRINT_HEAD=1")
	cmd.Stdout = output
	// Keep the live log and a bounded diagnostic for the audit record.
	// A descendant can retain the pipe after the direct child exits.
	cmd.WaitDelay = time.Second
	// A signaled child has no exit code. Distinguish its own signal from
	// cancellation by the command context while the child was still alive.
	var stoppedByContext atomic.Bool
	stopChild := cmd.Cancel
	cmd.Cancel = func() error {
		err := stopChild()
		stoppedByContext.Store(err == nil)
		return err
	}
	diagnostic := stderrCapture{log: log}
	cmd.Stderr = &diagnostic
	if err := cmd.Run(); err != nil {
		// A deadline reached just while draining stderr is not a timeout.
		if cause := cctx.Err(); cause != nil && (cmd.ProcessState == nil || stoppedByContext.Load()) {
			if ctx.Err() != nil {
				return fmt.Errorf("%s: %w", name, cause)
			}
			return fmt.Errorf("%s timed out after %s: %w", name, timeout, cause)
		}
		// ErrWaitDelay means the child succeeded but an inherited pipe
		// remained open. Draining a log must not change that result.
		if errors.Is(err, exec.ErrWaitDelay) {
			return nil
		}
		if msg := diagnostic.excerpt(); msg != "" {
			return fmt.Errorf("%s: %w: %s", name, err, msg)
		}
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

const (
	maxStderrCapture = 4 * 1024
	maxStderrInError = 500
)

// stderrCapture retains the tail so progress cannot crowd out the cause.
// os/exec joins its copy goroutine before Run returns, even on WaitDelay.
type stderrCapture struct {
	log       io.Writer
	buf       []byte
	truncated bool
}

func (c *stderrCapture) Write(p []byte) (int, error) {
	// Continue draining if the service log is closed. Its write errors must
	// not replace the child status or suppress the audit excerpt.
	if c.log != nil {
		_, _ = c.log.Write(p)
	}
	n := len(p)
	if drop := len(c.buf) + n - maxStderrCapture; drop > 0 {
		c.truncated = true
		if n >= maxStderrCapture {
			c.buf = c.buf[:0]
			p = p[n-maxStderrCapture:]
		} else {
			c.buf = c.buf[:copy(c.buf, c.buf[drop:])]
		}
	}
	c.buf = append(c.buf, p...)
	return n, nil
}

func (c *stderrCapture) excerpt() string {
	b := c.buf
	// The byte limit may have split a multibyte character.
	for c.truncated && len(b) > 0 && !utf8.RuneStart(b[0]) {
		b = b[1:]
	}
	msg := strings.Join(strings.Fields(strings.ToValidUTF8(string(b), string(utf8.RuneError))), " ")
	if msg == "" {
		return ""
	}
	if runes := []rune(msg); len(runes) > maxStderrInError {
		return "..." + string(runes[len(runes)-maxStderrInError:])
	}
	if c.truncated {
		return "..." + msg
	}
	return msg
}

func detectRepo() (string, error) {
	// Bound the git call: a misconfigured credential helper can make
	// `git remote get-url` hang indefinitely, which would stall mergeloop
	// startup before the loop ever begins.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "remote", "get-url", "origin").Output()
	if err != nil {
		return "", err
	}
	raw := strings.TrimSuffix(strings.TrimSpace(string(out)), ".git")
	for _, prefix := range []string{"github.com/", "github.com:"} {
		if idx := strings.LastIndex(raw, prefix); idx >= 0 {
			return raw[idx+len(prefix):], nil
		}
	}
	return "", fmt.Errorf("cannot parse repo from %q", raw)
}
