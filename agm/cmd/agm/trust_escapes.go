package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/spf13/cobra"
	gitpkg "github.com/vbonnet/dear-agent/agm/internal/git"
	"github.com/vbonnet/dear-agent/agm/internal/ops"
)

var (
	trustEscapesRepo   string
	trustEscapesAuthor string
	trustEscapesDryRun bool
)

// defaultWatchdogAuthor is the login the main-health watchdog posts as: it
// files its briefs with the workflow's GITHUB_TOKEN.
const defaultWatchdogAuthor = "github-actions[bot]"

var trustEscapesCmd = &cobra.Command{
	Use:   "escapes",
	Short: "Attribute CI escapes on main to the sessions that opened them",
	Long: `Read the main-health watchdog's incident briefs ("main red — ..." issues)
for the ci-escape markers that name the pull request which turned main red,
and record an escaped_failure trust event for the session that opened that
pull request. The event has no score impact; it is counted per harness and
model by "agm trust subjects".

Only issues opened by the watchdog's login (--watchdog-author, by default
github-actions[bot]) are read, and only their body and the comments that
login wrote, since anyone can open or comment on an issue whose title looks
like a brief. A pull request is attributed only when
a session's archive event named it, so work done outside AGM is reported as
unmatched. Running it again records nothing new.

Requires the gh CLI, authenticated for the repository.`,
	Args: cobra.NoArgs,
	RunE: runTrustEscapes,
}

func init() {
	trustEscapesCmd.Flags().StringVar(&trustEscapesRepo, "repo", "", "GitHub repository (owner/name) whose watchdog briefs to read (required)")
	trustEscapesCmd.Flags().StringVar(&trustEscapesAuthor, "watchdog-author", defaultWatchdogAuthor, "GitHub login the main-health watchdog posts its briefs as")
	trustEscapesCmd.Flags().BoolVar(&trustEscapesDryRun, "dry-run", false, "Show what would be recorded without writing")
	_ = trustEscapesCmd.MarkFlagRequired("repo")
	trustCmd.AddCommand(trustEscapesCmd)
}

// escapeIssue is the slice of a GitHub issue (or comment) this command reads.
type escapeIssue struct {
	Number  int    `json:"number"`
	HTMLURL string `json:"html_url"`
	Body    string `json:"body"`
	User    struct {
		Login string `json:"login"`
	} `json:"user"`
}

// escapeRefsFromIssue reads markers from an issue the watchdog opened and
// from the watchdog's own comments on it. A title search alone does not show
// that an issue is a brief, so an issue or comment by anyone else is ignored.
func escapeRefsFromIssue(issue escapeIssue, comments []escapeIssue, watchdog string) []ops.EscapeRef {
	if watchdog == "" || !sameLogin(issue.User.Login, watchdog) {
		return nil
	}
	refs := ops.ParseEscapeMarkers(issue.Body, issue.HTMLURL)
	for _, c := range comments {
		if !sameLogin(c.User.Login, watchdog) {
			continue
		}
		refs = append(refs, ops.ParseEscapeMarkers(c.Body, issue.HTMLURL)...)
	}
	return refs
}

// sameLogin compares GitHub logins, which GitHub treats case-insensitively.
func sameLogin(a, b string) bool {
	return strings.EqualFold(a, b)
}

func runTrustEscapes(_ *cobra.Command, _ []string) error {
	if !gitpkg.ValidRepoSlug(trustEscapesRepo) {
		return handleError(ops.ErrInvalidInput("repo", "expected owner/name"))
	}
	watchdog := strings.TrimSpace(trustEscapesAuthor)
	if watchdog == "" {
		// A blank login matches no brief, so the import would report zero
		// escapes as if there were none.
		return handleError(ops.ErrInvalidInput("watchdog-author", "a GitHub login is required"))
	}

	issues, err := fetchEscapeIssues(trustEscapesRepo)
	if err != nil {
		return fmt.Errorf("read watchdog briefs: %w", err)
	}
	var escapes []ops.EscapeRef
	for _, issue := range issues {
		if !sameLogin(issue.User.Login, watchdog) {
			continue
		}
		comments, err := fetchIssueComments(trustEscapesRepo, issue.Number)
		if err != nil {
			return fmt.Errorf("read comments on #%d: %w", issue.Number, err)
		}
		escapes = append(escapes, escapeRefsFromIssue(issue, comments, watchdog)...)
	}

	result, err := ops.TrustRecordEscapes(newOpContext(), &ops.TrustRecordEscapesRequest{
		Repo:    trustEscapesRepo,
		Escapes: escapes,
		DryRun:  trustEscapesDryRun,
	})
	if err != nil {
		return handleError(err)
	}

	return printResult(result, func() {
		verb := "Recorded"
		if trustEscapesDryRun {
			verb = "Would record"
		}
		fmt.Printf("%s %d escaped_failure event(s); %d already recorded.\n", verb, len(result.Recorded), result.AlreadyRecorded)
		for _, r := range result.Recorded {
			fmt.Printf("  %-30s  PR #%d  %s  %s\n", r.SessionName, r.Escape.PRNumber, shortEscapeSHA(r.Escape.MainSHA), r.Escape.Class)
		}
		if len(result.Unmatched) > 0 {
			nums := make([]string, len(result.Unmatched))
			for i, n := range result.Unmatched {
				nums[i] = fmt.Sprintf("#%d", n)
			}
			fmt.Printf("No session recorded opening: %s\n", strings.Join(nums, ", "))
		}
	})
}

func shortEscapeSHA(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

// GitHub's search API returns at most 1,000 results for a query, so ten pages
// is every page there is; beyond that the import would be partial.
const escapeSearchPages = 10

// escapeCommentPages bounds a runaway comment listing. A brief with more
// comments than this is reported as an error rather than read in part.
const escapeCommentPages = 100

// runGH runs gh with prompts and update checks off. It is a variable so
// tests can stand in for gh.
var runGH = func(ctx context.Context, args ...string) ([]byte, error) {
	if _, err := exec.LookPath("gh"); err != nil {
		return nil, fmt.Errorf("gh CLI not found: %w", err)
	}
	cmd := exec.CommandContext(ctx, "gh", args...)
	cmd.Env = append(os.Environ(), "GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1")
	return cmd.Output()
}

func fetchEscapeIssues(repo string) ([]escapeIssue, error) {
	var all []escapeIssue
	q := fmt.Sprintf(`repo:%s is:issue in:title "main red"`, repo)
	for page := 1; page <= escapeSearchPages; page++ {
		var resp struct {
			TotalCount        int           `json:"total_count"`
			IncompleteResults bool          `json:"incomplete_results"`
			Items             []escapeIssue `json:"items"`
		}
		if err := ghAPI(&resp, "search/issues", "-X", "GET",
			"-f", "q="+q, "-f", "per_page=100", "-f", fmt.Sprintf("page=%d", page)); err != nil {
			return nil, err
		}
		if resp.IncompleteResults {
			return nil, fmt.Errorf("GitHub search timed out and returned partial results for %s; try again", repo)
		}
		all = append(all, resp.Items...)
		if len(resp.Items) < 100 || len(all) >= resp.TotalCount {
			if len(all) < resp.TotalCount {
				return nil, fmt.Errorf("GitHub search returned %d of %d watchdog briefs for %s", len(all), resp.TotalCount, repo)
			}
			return all, nil
		}
	}
	return nil, fmt.Errorf("more than %d watchdog briefs match in %s, beyond what GitHub search returns", len(all), repo)
}

func fetchIssueComments(repo string, number int) ([]escapeIssue, error) {
	var all []escapeIssue
	for page := 1; page <= escapeCommentPages; page++ {
		var batch []escapeIssue
		if err := ghAPI(&batch, fmt.Sprintf("repos/%s/issues/%d/comments?per_page=100&page=%d", repo, number, page)); err != nil {
			return nil, err
		}
		all = append(all, batch...)
		if len(batch) < 100 {
			return all, nil
		}
	}
	return nil, fmt.Errorf("issue #%d in %s has more than %d comments; refusing to read it in part", number, repo, len(all))
}

// ghAPI calls `gh api <endpoint> [flags...]` and decodes the JSON answer. An
// error names the endpoint and carries the first part of gh's stderr.
func ghAPI(out any, endpoint string, flags ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	data, err := runGH(ctx, append([]string{"api", endpoint}, flags...)...)
	if err != nil {
		return fmt.Errorf("gh api %s: %w%s", endpoint, err, ghStderr(err))
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("gh api %s: decode: %w", endpoint, err)
	}
	return nil
}

const ghStderrLimit = 300

func ghStderr(err error) string {
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		return ""
	}
	msg := strings.TrimSpace(string(exitErr.Stderr))
	if msg == "" {
		return ""
	}
	if len(msg) > ghStderrLimit {
		msg = msg[:ghStderrLimit] + "..."
	}
	return ": " + msg
}
