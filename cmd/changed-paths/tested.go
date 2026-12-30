package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const (
	actionsAppID     = 15368 // GitHub Actions; no other app's check counts
	macShardPrefix   = "Tests (macos-latest, "
	macRequiredCheck = "Build & Test (macos-latest)"

	bothSystems = `["ubuntu-latest","macos-latest"]`
	linuxOnly   = `["ubuntu-latest"]`

	apiTimeout      = 30 * time.Second
	maxResponseSize = 8 << 20
)

// mergedPush is one push to main, as the runner's environment describes it.
type mergedPush struct {
	apiURL, repository, sha, token string
}

// runTestedOnPR decides which systems a push to main still has to be tested on.
// main takes only squash merges of up-to-date pull requests, so the pushed
// files are normally the ones the pull request passed with, and testing them
// again on a Mac makes other pull requests wait for one. Whatever can't be
// shown means that both systems run.
func runTestedOnPR(out io.Writer) error {
	ctx, cancel := context.WithTimeout(context.Background(), apiTimeout)
	defer cancel()
	systems := bothSystems
	pr, err := mergedPush{
		apiURL:     os.Getenv("GITHUB_API_URL"),
		repository: os.Getenv("GITHUB_REPOSITORY"),
		sha:        os.Getenv("GITHUB_SHA"),
		token:      os.Getenv("GH_TOKEN"),
	}.testedOnMac(ctx)
	if err != nil {
		fmt.Fprintf(out, "::notice ::Testing on both systems: %v\n", err)
	} else {
		systems = linuxOnly
		fmt.Fprintf(out, "::notice ::The same files passed every macOS test on pull request #%d, so macOS is skipped here.\n", pr)
	}
	return appendOutput("systems=" + systems + "\n")
}

// testedOnMac returns the pull request whose macOS tests passed on exactly the
// files of this push, or an error that says why there is none.
func (p mergedPush) testedOnMac(ctx context.Context) (int, error) {
	if p.apiURL == "" || p.repository == "" || p.sha == "" || p.token == "" {
		return 0, errors.New("the API address, repository, commit or token is missing")
	}
	number, head, err := p.mergedPullRequest(ctx)
	if err != nil {
		return 0, err
	}
	if err := p.sameFiles(ctx, head); err != nil {
		return 0, fmt.Errorf("pull request #%d: %w", number, err)
	}
	if err := p.passedOnMac(ctx, head); err != nil {
		return 0, fmt.Errorf("pull request #%d: %w", number, err)
	}
	return number, nil
}

// mergedPullRequest returns the pull request that made this commit, and its head.
func (p mergedPush) mergedPullRequest(ctx context.Context) (int, string, error) {
	var pulls []struct {
		Number         int
		MergedAt       string `json:"merged_at"`
		MergeCommitSHA string `json:"merge_commit_sha"`
		Head           struct{ SHA string }
	}
	if err := p.get(ctx, "/commits/"+p.sha+"/pulls", &pulls); err != nil {
		return 0, "", err
	}
	for _, pull := range pulls {
		if pull.MergedAt != "" && pull.MergeCommitSHA == p.sha && pull.Head.SHA != "" {
			return pull.Number, pull.Head.SHA, nil
		}
	}
	return 0, "", fmt.Errorf("no merged pull request made commit %s", p.sha)
}

// sameFiles fails unless this push and head hold the same files.
func (p mergedPush) sameFiles(ctx context.Context, head string) error {
	pushed, err := p.tree(ctx, p.sha)
	if err != nil {
		return err
	}
	tested, err := p.tree(ctx, head)
	if err != nil {
		return err
	}
	if pushed != tested {
		return errors.New("its files differ from the pushed ones")
	}
	return nil
}

// passedOnMac fails unless the macOS tests ran on head and all passed.
func (p mergedPush) passedOnMac(ctx context.Context, head string) error {
	var checks struct {
		TotalCount int `json:"total_count"`
		CheckRuns  []struct {
			Name, Conclusion string
			App              struct{ ID int }
		} `json:"check_runs"`
	}
	if err := p.get(ctx, fmt.Sprintf("/commits/%s/check-runs?filter=latest&per_page=100&app_id=%d", head, actionsAppID), &checks); err != nil {
		return err
	}
	if checks.TotalCount != len(checks.CheckRuns) {
		return fmt.Errorf("it has %d checks and only %d were read", checks.TotalCount, len(checks.CheckRuns))
	}
	// The required check also passes when nothing had to be built, so at least
	// one shard must have run. It fails unless every shard passed.
	shards, required := 0, false
	for _, check := range checks.CheckRuns {
		isShard := strings.HasPrefix(check.Name, macShardPrefix)
		if check.App.ID != actionsAppID || (!isShard && check.Name != macRequiredCheck) {
			continue
		}
		if check.Conclusion != "success" {
			return fmt.Errorf("%q ended as %q", check.Name, check.Conclusion)
		}
		if isShard {
			shards++
		} else {
			required = true
		}
	}
	if shards == 0 || !required {
		return errors.New("its head has no finished macOS tests")
	}
	return nil
}

func (p mergedPush) tree(ctx context.Context, sha string) (string, error) {
	var commit struct {
		SHA  string
		Tree struct{ SHA string }
	}
	if err := p.get(ctx, "/git/commits/"+url.PathEscape(sha), &commit); err != nil {
		return "", err
	}
	if commit.SHA != sha || commit.Tree.SHA == "" {
		return "", fmt.Errorf("GitHub's answer for commit %s names %q and tree %q", sha, commit.SHA, commit.Tree.SHA)
	}
	return commit.Tree.SHA, nil
}

func (p mergedPush) get(ctx context.Context, path string, into any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.apiURL+"/repos/"+p.repository+path, nil)
	if err != nil {
		return fmt.Errorf("build request for %s: %w", path, err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", "Bearer "+p.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("ask GitHub: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GitHub answered %s for %s", resp.Status, path)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxResponseSize)).Decode(into); err != nil {
		return fmt.Errorf("read GitHub's answer for %s: %w", path, err)
	}
	return nil
}
