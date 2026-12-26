package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/vbonnet/dear-agent/agm/internal/ops"
)

var (
	trustEscapesRepo   string
	trustEscapesDryRun bool
)

var trustEscapesCmd = &cobra.Command{
	Use:   "escapes",
	Short: "Attribute CI escapes on main to the sessions that opened them",
	Long: `Read the main-health watchdog's incident briefs ("main red — ..." issues)
for the ci-escape markers that name the pull request which turned main red,
and record an escaped_failure trust event for the session that opened that
pull request. The event has no score impact; it is counted per harness and
model by "agm trust subjects".

Only the issue body and comments written by the issue's author are read,
since anyone can comment on an issue. A pull request is attributed only when
a session's archive event named it, so work done outside AGM is reported as
unmatched. Running it again records nothing new.

Requires the gh CLI, authenticated for the repository.`,
	Args: cobra.NoArgs,
	RunE: runTrustEscapes,
}

func init() {
	trustEscapesCmd.Flags().StringVar(&trustEscapesRepo, "repo", "", "GitHub repository (owner/name) whose watchdog briefs to read (required)")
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

// escapeRefsFromIssue reads markers from the issue body and from comments by
// the issue's author. Markers from anyone else are ignored.
func escapeRefsFromIssue(issue escapeIssue, comments []escapeIssue) []ops.EscapeRef {
	refs := ops.ParseEscapeMarkers(issue.Body, issue.HTMLURL)
	for _, c := range comments {
		if c.User.Login == "" || c.User.Login != issue.User.Login {
			continue
		}
		refs = append(refs, ops.ParseEscapeMarkers(c.Body, issue.HTMLURL)...)
	}
	return refs
}

func runTrustEscapes(_ *cobra.Command, _ []string) error {
	if ops.RepoSlugFromRemote("https://github.com/"+trustEscapesRepo) != trustEscapesRepo {
		return handleError(ops.ErrInvalidInput("repo", "expected owner/name"))
	}

	issues, err := fetchEscapeIssues(trustEscapesRepo)
	if err != nil {
		return fmt.Errorf("read watchdog briefs: %w", err)
	}
	var escapes []ops.EscapeRef
	for _, issue := range issues {
		comments, err := fetchIssueComments(trustEscapesRepo, issue.Number)
		if err != nil {
			return fmt.Errorf("read comments on #%d: %w", issue.Number, err)
		}
		escapes = append(escapes, escapeRefsFromIssue(issue, comments)...)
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

const escapeFetchPages = 10

func fetchEscapeIssues(repo string) ([]escapeIssue, error) {
	var all []escapeIssue
	for page := 1; page <= escapeFetchPages; page++ {
		var resp struct {
			Items []escapeIssue `json:"items"`
		}
		q := fmt.Sprintf(`repo:%s is:issue in:title "main red"`, repo)
		if err := ghJSON(&resp, "api", "-X", "GET", "search/issues",
			"-f", "q="+q, "-f", "per_page=100", "-f", fmt.Sprintf("page=%d", page)); err != nil {
			return nil, err
		}
		all = append(all, resp.Items...)
		if len(resp.Items) < 100 {
			break
		}
	}
	return all, nil
}

func fetchIssueComments(repo string, number int) ([]escapeIssue, error) {
	var all []escapeIssue
	for page := 1; page <= escapeFetchPages; page++ {
		var batch []escapeIssue
		if err := ghJSON(&batch, "api", fmt.Sprintf("repos/%s/issues/%d/comments?per_page=100&page=%d", repo, number, page)); err != nil {
			return nil, err
		}
		all = append(all, batch...)
		if len(batch) < 100 {
			break
		}
	}
	return all, nil
}

func ghJSON(out any, args ...string) error {
	if _, err := exec.LookPath("gh"); err != nil {
		return fmt.Errorf("gh CLI not found: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "gh", args...)
	cmd.Env = append(os.Environ(), "GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1")
	data, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("gh %s: %w", args[1], err)
	}
	return json.Unmarshal(data, out)
}
