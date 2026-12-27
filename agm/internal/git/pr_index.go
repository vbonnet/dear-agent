package git

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

const (
	// prIndexLimit caps how many pull requests one index load asks for. An
	// index that hits the cap is marked incomplete, so a miss is not an answer.
	prIndexLimit = 5000
	// prIndexTimeout bounds the one call that replaces a call per branch.
	prIndexTimeout = 90 * time.Second
	// prHeadFetchTimeout bounds fetching a merged pull request's head commit.
	prHeadFetchTimeout = 30 * time.Second
)

// PullRequestHead is the pull request that speaks for a branch.
type PullRequestHead struct {
	Number  int
	State   string // "MERGED", "OPEN" or "CLOSED"
	HeadOID string // the head commit GitHub recorded for it
}

// PRIndex answers "what became of this branch's pull request" for every branch
// of one repository from a single gh call. Asking per branch costs a network
// round trip each, which is more than a hook's whole time limit once a hundred
// worktrees have piled up.
type PRIndex struct {
	byBranch map[string]PullRequestHead
	// Complete is false when the listing was cut at its limit, so that a
	// missing branch may still have an older pull request.
	Complete bool
}

// Lookup returns the pull request for branch, if the index holds one.
func (i *PRIndex) Lookup(branch string) (PullRequestHead, bool) {
	if i == nil {
		return PullRequestHead{}, false
	}
	pr, ok := i.byBranch[branch]
	return pr, ok
}

type prListEntry struct {
	Number            int    `json:"number"`
	State             string `json:"state"`
	HeadRefName       string `json:"headRefName"`
	HeadRefOid        string `json:"headRefOid"`
	IsCrossRepository bool   `json:"isCrossRepository"`
}

// LoadPRIndex lists the pull requests of the repository at repoPath. It uses
// the same non-prompting invocation as PRState and returns an error, never a
// partial index, when the listing cannot be trusted.
func LoadPRIndex(repoPath string) (*PRIndex, error) {
	gitRoot, err := findGitRoot(repoPath)
	if err != nil {
		return nil, fmt.Errorf("not a git repository: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), prIndexTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "gh", "pr", "list",
		"--state", "all",
		"--limit", strconv.Itoa(prIndexLimit),
		"--json", "number,state,headRefName,headRefOid,isCrossRepository")
	cmd.Dir = gitRoot
	cmd.Env = nonInteractiveEnv()
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("gh pr list in %s: %w", gitRoot, err)
	}
	var entries []prListEntry
	if err := json.Unmarshal(out, &entries); err != nil {
		return nil, fmt.Errorf("parse gh pr list output: %w", err)
	}
	return newPRIndex(entries, prIndexLimit), nil
}

// newPRIndex keeps one pull request per branch: an open one if there is any,
// otherwise the most recent. A pull request from a fork is left out, because
// anyone can open one from a branch that has the same name as a local branch.
func newPRIndex(entries []prListEntry, limit int) *PRIndex {
	idx := &PRIndex{byBranch: map[string]PullRequestHead{}, Complete: len(entries) < limit}
	for _, e := range entries {
		if e.IsCrossRepository || e.HeadRefName == "" {
			continue
		}
		cur, seen := idx.byBranch[e.HeadRefName]
		newer := e.Number > cur.Number
		if cur.State == "OPEN" && e.State != "OPEN" {
			newer = false
		} else if e.State == "OPEN" && cur.State != "OPEN" {
			newer = true
		}
		if !seen || newer {
			idx.byBranch[e.HeadRefName] = PullRequestHead{Number: e.Number, State: e.State, HeadOID: e.HeadRefOid}
		}
	}
	return idx
}

// PullRequestForBranch asks gh for the one pull request whose head is exactly
// branch. known is false under the same conditions as PRState.
func PullRequestForBranch(repoPath, branch string) (pr PullRequestHead, known bool) {
	if branch == "" {
		return PullRequestHead{}, false
	}
	gitRoot, err := findGitRoot(repoPath)
	if err != nil {
		return PullRequestHead{}, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), prCheckTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "gh", "pr", "view",
		"--json", "number,state,headRefName,headRefOid,isCrossRepository", "--", branch)
	cmd.Dir = gitRoot
	cmd.Env = nonInteractiveEnv()
	out, err := cmd.Output()
	if err != nil {
		return PullRequestHead{}, false
	}
	var e prListEntry
	if err := json.Unmarshal(out, &e); err != nil || e.HeadRefName != branch || e.IsCrossRepository {
		return PullRequestHead{}, false
	}
	return PullRequestHead{Number: e.Number, State: e.State, HeadOID: e.HeadRefOid}, true
}

// HasCommitsBeyondPR reports whether branch holds commits that pr's head never
// contained. A merged pull request proves only that its own commits landed: a
// session that kept committing on the branch afterwards has work that exists
// nowhere else, and removing the branch would lose it.
//
// The head commit is fetched when it is missing locally, which is the usual
// case after GitHub updated the branch from its base before merging. On any
// error it returns (true, err), so an unverifiable branch is kept.
func HasCommitsBeyondPR(repoPath, branch string, pr PullRequestHead) (bool, error) {
	if branch == "" || pr.HeadOID == "" {
		return true, errors.New("branch and pull request head must both be known")
	}
	gitRoot, err := findGitRoot(repoPath)
	if err != nil {
		return true, fmt.Errorf("not a git repository: %w", err)
	}
	out, err := gitCommand(context.Background(), gitRoot, "rev-parse", "--verify", "--end-of-options",
		"refs/heads/"+branch+"^{commit}").Output()
	if err != nil {
		return true, fmt.Errorf("resolve branch %s: %w", branch, err)
	}
	tip := strings.TrimSpace(string(out))
	if tip == pr.HeadOID {
		return false, nil
	}
	if !hasCommit(gitRoot, pr.HeadOID) {
		if err := fetchPRHead(gitRoot, pr.Number); err != nil {
			return true, err
		}
	}
	contained, err := IsAncestor(gitRoot, tip, pr.HeadOID)
	if err != nil {
		return true, err
	}
	return !contained, nil
}

func hasCommit(gitRoot, oid string) bool {
	return gitCommand(context.Background(), gitRoot, "cat-file", "-e", oid+"^{commit}").Run() == nil
}

// fetchPRHead brings a pull request's head commit into the object store
// without creating a ref or touching FETCH_HEAD.
func fetchPRHead(gitRoot string, number int) error {
	if number <= 0 {
		return errors.New("pull request number is unknown")
	}
	ctx, cancel := context.WithTimeout(context.Background(), prHeadFetchTimeout)
	defer cancel()
	cmd := gitCommand(ctx, gitRoot, "fetch", "--quiet", "--no-tags",
		"--no-write-fetch-head", "origin", fmt.Sprintf("refs/pull/%d/head", number))
	cmd.Env = nonInteractiveEnv()
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("fetch head of pull request %d: %w: %s", number, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func nonInteractiveEnv() []string {
	return append(withoutRepository(os.Environ()),
		"GIT_TERMINAL_PROMPT=0",
		"GH_PROMPT_DISABLED=1",
		"GH_NO_UPDATE_NOTIFIER=1",
	)
}
