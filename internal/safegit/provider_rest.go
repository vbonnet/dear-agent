package safegit

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Everything here answers a question the gates otherwise ask through GraphQL.
// Each reader fails when its answer could be incomplete, because an omission
// would read as "nothing is wrong".

// restGet reads path, which is below the repository, and decodes the reply into
// out. Every read goes through here, so none of them can skip the check on the
// repository name.
func restGet(ctx context.Context, out any, repo, path string, flags ...string) error {
	repoPath, err := escapedRepoPath(repo)
	if err != nil {
		return err
	}
	args := append([]string{"api"}, flags...)
	cmd := promptDisabledGHCommandContext(ctx, append(args, "repos/"+repoPath+"/"+path)...)
	cmd.WaitDelay = mergeConfirmationCommandWaitDelay
	data, err := runCommand(cmd)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("parsing reply: %w", err)
	}
	return nil
}

// restPages reads every page of a list. A list with nothing in it still has one
// page that says so, so no pages at all is a missing answer.
func restPages[P any](ctx context.Context, repo, path string) ([]P, error) {
	var pages []P
	if err := restGet(ctx, &pages, repo, path, "--paginate", "--slurp"); err != nil {
		return nil, err
	}
	if len(pages) == 0 {
		return nil, fmt.Errorf("reply has no pages")
	}
	return pages, nil
}

// restList reads every page of an endpoint whose reply is an array.
func restList[T any](ctx context.Context, repo, path string) ([]T, error) {
	pages, err := restPages[[]T](ctx, repo, path)
	if err != nil {
		return nil, err
	}
	var all []T
	for i, page := range pages {
		if page == nil {
			return nil, fmt.Errorf("page %d has no list", i+1)
		}
		all = append(all, page...)
	}
	return all, nil
}

type restPull struct {
	Number         int    `json:"number"`
	Title          string `json:"title"`
	URL            string `json:"html_url"`
	State          string `json:"state"`
	Merged         bool   `json:"merged"`
	Draft          *bool  `json:"draft"`
	Mergeable      *bool  `json:"mergeable"`
	MergeableState string `json:"mergeable_state"`
	Commits        int    `json:"commits"`
	Base           struct {
		Ref string `json:"ref"`
	} `json:"base"`
	Head struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo *struct {
			Name  string `json:"name"`
			Owner struct {
				Login string `json:"login"`
			} `json:"owner"`
		} `json:"repo"`
	} `json:"head"`
}

func restReadPull(ctx context.Context, prNum int, repo string) (restPull, error) {
	var pr restPull
	if err := restGet(ctx, &pr, repo, fmt.Sprintf("pulls/%d", prNum)); err != nil {
		return restPull{}, fmt.Errorf("reading PR #%d: %w", prNum, err)
	}
	if pr.Number != prNum || !validGitOID(pr.Head.SHA) {
		return restPull{}, fmt.Errorf("reading PR #%d: reply is not that pull request", prNum)
	}
	if pr.State == "" || pr.Draft == nil || pr.MergeableState == "" || pr.Base.Ref == "" {
		return restPull{}, fmt.Errorf("reading PR #%d: reply is missing its state, draft flag, merge state or base", prNum)
	}
	return pr, nil
}

// restPRView builds the object `gh pr view --json fields` would print. A field
// it has no answer for is an error, so a new gate cannot read a silent zero.
func restPRView(ctx context.Context, prNum int, repo, fields string) ([]byte, error) {
	pr, err := restReadPull(ctx, prNum, repo)
	if err != nil {
		return nil, err
	}
	answers := restPRFields(pr)
	view := make(map[string]any)
	for field := range strings.SplitSeq(fields, ",") {
		value, ok := answers[field]
		switch {
		case ok:
		case field == "commits":
			value, err = restPRCommits(ctx, pr, repo)
		case field == "reviews":
			value, err = restPRReviews(ctx, prNum, repo)
		default:
			err = fmt.Errorf("field %q cannot be read over REST", field)
		}
		if err != nil {
			return nil, err
		}
		view[field] = value
	}
	return json.Marshal(view)
}

// restPRFields answers the fields that come with the pull request itself.
func restPRFields(pr restPull) map[string]any {
	var headName, headOwner string
	if pr.Head.Repo != nil {
		headName, headOwner = pr.Head.Repo.Name, pr.Head.Repo.Owner.Login
	}
	return map[string]any{
		"number":           pr.Number,
		"title":            pr.Title,
		"url":              pr.URL,
		"state":            restPRState(pr),
		"isDraft":          *pr.Draft,
		"mergeable":        restMergeable(pr.Mergeable),
		"mergeStateStatus": strings.ToUpper(pr.MergeableState),
		// REST has no review decision. Only pr-blockers reads it, to name the
		// cause of a block it then reports as unknown.
		"reviewDecision":      "",
		"baseRefName":         pr.Base.Ref,
		"headRefName":         pr.Head.Ref,
		"headRefOid":          pr.Head.SHA,
		"headRepository":      map[string]string{"name": headName},
		"headRepositoryOwner": map[string]string{"login": headOwner},
	}
}

func restPRState(pr restPull) string {
	if pr.Merged {
		return "MERGED"
	}
	return strings.ToUpper(pr.State)
}

func restMergeable(mergeable *bool) string {
	switch {
	case mergeable == nil:
		return "UNKNOWN"
	case *mergeable:
		return "MERGEABLE"
	default:
		return "CONFLICTING"
	}
}

// restPRCommits lists the commits the soak gate dates. GitHub lists at most 250
// of them, so the head has to be among them for its age to count.
func restPRCommits(ctx context.Context, pr restPull, repo string) (any, error) {
	type commit struct {
		SHA    string `json:"sha"`
		Commit struct {
			Committer struct {
				Date time.Time `json:"date"`
			} `json:"committer"`
		} `json:"commit"`
	}
	commits, err := restList[commit](ctx, repo, fmt.Sprintf("pulls/%d/commits?per_page=100", pr.Number))
	if err != nil {
		return nil, fmt.Errorf("listing commits: %w", err)
	}
	dates := make([]map[string]time.Time, 0, len(commits))
	headDated := false
	for _, c := range commits {
		if c.SHA == "" || c.Commit.Committer.Date.IsZero() {
			return nil, fmt.Errorf("listing commits: an entry is missing its SHA or date")
		}
		dates = append(dates, map[string]time.Time{"committedDate": c.Commit.Committer.Date})
		headDated = headDated || c.SHA == pr.Head.SHA
	}
	if !headDated {
		return nil, fmt.Errorf("listing commits: no entry for head %s among %d commits", pr.Head.SHA, len(commits))
	}
	return dates, nil
}

func restPRReviews(ctx context.Context, prNum int, repo string) (any, error) {
	type review struct {
		User struct {
			Login string `json:"login"`
		} `json:"user"`
		State       string     `json:"state"`
		SubmittedAt *time.Time `json:"submitted_at"`
	}
	reviews, err := restList[review](ctx, repo, fmt.Sprintf("pulls/%d/reviews?per_page=100", prNum))
	if err != nil {
		return nil, fmt.Errorf("listing reviews: %w", err)
	}
	out := make([]map[string]any, 0, len(reviews))
	for _, r := range reviews {
		if r.State == "PENDING" {
			continue // not submitted yet
		}
		if r.State == "" || r.SubmittedAt == nil || r.SubmittedAt.IsZero() {
			return nil, fmt.Errorf("listing reviews: an entry is missing its state or time")
		}
		out = append(out, map[string]any{
			"author":      map[string]string{"login": r.User.Login},
			"state":       r.State,
			"submittedAt": r.SubmittedAt,
		})
	}
	return out, nil
}
