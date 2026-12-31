package safegit

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strconv"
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
	data, err := readForGate(ctx, append(args, "repos/"+repoPath+"/"+path)...)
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
	return joinPages(pages)
}

// joinPages joins the pages of an array reply once each one has its list.
func joinPages[T any](pages [][]T) ([]T, error) {
	if len(pages) == 0 {
		return nil, fmt.Errorf("reply has no pages")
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

// countedPage is one page of a list that also states its full length. Both
// parts are nil when the reply leaves them out, which an empty list does not.
type countedPage[T any] struct {
	total *int
	items []T
}

// collectCounted joins the pages once each one states its count and its list,
// and together they hold as many entries as GitHub counted.
func collectCounted[T any](pages []countedPage[T]) ([]T, error) {
	var all []T
	total := 0
	for i, page := range pages {
		if page.total == nil || page.items == nil {
			return nil, fmt.Errorf("page %d is missing its count or its list", i+1)
		}
		if *page.total < 0 {
			return nil, fmt.Errorf("page %d counts %d entries", i+1, *page.total)
		}
		total = max(total, *page.total)
		all = append(all, page.items...)
	}
	if len(all) < total {
		return nil, fmt.Errorf("got %d of %d", len(all), total)
	}
	return all, nil
}

type restPull struct {
	Number         int       `json:"number"`
	Title          string    `json:"title"`
	URL            string    `json:"html_url"`
	State          string    `json:"state"`
	Merged         bool      `json:"merged"`
	Draft          *bool     `json:"draft"`
	Mergeable      *bool     `json:"mergeable"`
	MergeableState string    `json:"mergeable_state"`
	Commits        int       `json:"commits"`
	User           *restUser `json:"user"`
	Labels         []struct {
		Name string `json:"name"`
	} `json:"labels"`
	Base struct {
		Ref  string        `json:"ref"`
		Repo *restRepoName `json:"repo"`
	} `json:"base"`
	Head struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo *struct {
			restRepoName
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

// CloudPRView returns the JSON object `gh pr view --json fields` prints, for a
// session where RESTOnlySession is true. It fails on a field that REST has no
// answer for, except reviewDecision, which is always empty.
func CloudPRView(ctx context.Context, prNum int, repo, fields string) ([]byte, error) {
	return restPRView(ctx, prNum, repo, fields)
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
		case field == "labels":
			value, err = restPRLabels(pr)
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
	var headRepo *restRepoName
	if pr.Head.Repo != nil {
		headName, headOwner, headRepo = pr.Head.Repo.Name, pr.Head.Repo.Owner.Login, &pr.Head.Repo.restRepoName
	}
	return map[string]any{
		"number":           pr.Number,
		"title":            pr.Title,
		"author":           map[string]string{"login": pr.User.ghLogin()},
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
		"isCrossRepository":   crossRepository(headRepo, pr.Base.Repo),
	}
}

// restPRLabels fails without a list, since a label can hold a merge.
func restPRLabels(pr restPull) (any, error) {
	if pr.Labels == nil {
		return nil, fmt.Errorf("reading PR #%d: reply has no list of labels", pr.Number)
	}
	for _, label := range pr.Labels {
		if label.Name == "" {
			return nil, fmt.Errorf("reading PR #%d: a label has no name", pr.Number)
		}
	}
	return pr.Labels, nil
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

// restCheck is one check run or commit status on the head commit.
type restCheck struct {
	Name  string `json:"name"`
	State string `json:"state"`
	Link  string `json:"link"`

	appID     int64
	isStatus  bool
	completed bool
	started   time.Time
	source    string // workflow and event, or the suite when it has neither

	// GitHub does not count these toward a required check: a run of a workflow
	// that a newer run has replaced, and one started by an event that says
	// nothing about the pull request, such as workflow_dispatch.
	replaced, ineligible bool
}

// satisfies reports whether the check answers a required identity. A commit
// status does not say which app posted it, so it never answers a scoped one.
func (c restCheck) satisfies(want requiredCheckIdentity) bool {
	if c.Name != want.Context || c.replaced || c.ineligible {
		return false
	}
	return !want.Scoped || (!c.isStatus && c.appID == want.IntegrationID)
}

// restChecksJSON returns the checks on the pull request's head commit, limited
// to the ones policy requires when it is given.
func restChecksJSON(ctx context.Context, prNum int, repo string, policy *requiredCheckPolicy) ([]byte, error) {
	pr, err := restReadPull(ctx, prNum, repo)
	if err != nil {
		return nil, err
	}
	checks, err := restHeadChecks(ctx, repo, pr.Head.SHA)
	if err != nil {
		return nil, fmt.Errorf("reading checks on %s: %w", pr.Head.SHA, err)
	}
	selected := make([]restCheck, 0, len(checks))
	for _, check := range checks {
		if policy == nil || policy.requires(check) {
			selected = append(selected, check)
		}
	}
	return json.Marshal(selected)
}

func (p requiredCheckPolicy) requires(check restCheck) bool {
	for identity := range p.Identities {
		if check.satisfies(identity) {
			return true
		}
	}
	return false
}

func restHeadChecks(ctx context.Context, repo, sha string) ([]restCheck, error) {
	runs, err := restCheckRuns(ctx, repo, sha)
	if err != nil {
		return nil, err
	}
	statuses, err := restStatuses(ctx, repo, sha)
	if err != nil {
		return nil, err
	}
	return append(latestChecks(runs), statuses...), nil
}

func restCheckRuns(ctx context.Context, repo, sha string) ([]restCheck, error) {
	type run struct {
		Name       string     `json:"name"`
		Status     string     `json:"status"`
		Conclusion *string    `json:"conclusion"`
		DetailsURL string     `json:"details_url"`
		StartedAt  *time.Time `json:"started_at"`
		App        struct {
			ID int64 `json:"id"`
		} `json:"app"`
		CheckSuite struct {
			ID int64 `json:"id"`
		} `json:"check_suite"`
	}
	type reply struct {
		TotalCount *int  `json:"total_count"`
		CheckRuns  []run `json:"check_runs"`
	}
	replies, err := restPages[reply](ctx, repo, fmt.Sprintf("commits/%s/check-runs?filter=latest&per_page=100", sha))
	if err != nil {
		return nil, fmt.Errorf("listing check runs: %w", err)
	}
	pages := make([]countedPage[run], 0, len(replies))
	for _, page := range replies {
		pages = append(pages, countedPage[run]{page.TotalCount, page.CheckRuns})
	}
	runs, err := collectCounted(pages)
	if err != nil {
		return nil, fmt.Errorf("listing check runs: %w", err)
	}
	suites, err := restWorkflowSuites(ctx, repo, sha)
	if err != nil {
		return nil, err
	}
	checks := make([]restCheck, 0, len(runs))
	for _, r := range runs {
		if r.Name == "" || r.Status == "" || r.CheckSuite.ID == 0 {
			return nil, fmt.Errorf("listing check runs: an entry is missing its name, status or suite")
		}
		check := restCheck{Name: r.Name, State: strings.ToUpper(r.Status), Link: r.DetailsURL, appID: r.App.ID}
		if r.Status == "completed" {
			if r.Conclusion == nil || *r.Conclusion == "" {
				return nil, fmt.Errorf("listing check runs: %s is completed without a conclusion", r.Name)
			}
			check.completed = true
			check.State = strings.ToUpper(*r.Conclusion)
		}
		if r.StartedAt != nil {
			check.started = *r.StartedAt
		}
		if suite, ok := suites[r.CheckSuite.ID]; ok {
			check.source, check.replaced, check.ineligible = suite.source, suite.replaced, !requiredCheckEvents[suite.event]
		} else {
			check.source = "suite " + strconv.FormatInt(r.CheckSuite.ID, 10)
		}
		checks = append(checks, check)
	}
	return checks, nil
}

// requiredCheckEvents are the events whose workflow runs GitHub lets answer a
// required check, as listed under "Troubleshooting required status checks".
var requiredCheckEvents = map[string]bool{
	"push": true, "pull_request": true, "pull_request_review": true, "pull_request_target": true,
	"deployment": true, "deployment_status": true, "merge_group": true,
}

// workflowSuite is the check suite of one workflow run.
type workflowSuite struct {
	source, event string
	number        int64 // counts up over the runs of a workflow
	replaced      bool
}

// restWorkflowSuites names the workflow and event behind each check suite, which
// is what tells a rerun of a check from a different check of the same name.
func restWorkflowSuites(ctx context.Context, repo, sha string) (map[int64]workflowSuite, error) {
	type run struct {
		WorkflowID   int64  `json:"workflow_id"`
		RunNumber    int64  `json:"run_number"`
		Event        string `json:"event"`
		CheckSuiteID int64  `json:"check_suite_id"`
	}
	type reply struct {
		TotalCount   *int  `json:"total_count"`
		WorkflowRuns []run `json:"workflow_runs"`
	}
	replies, err := restPages[reply](ctx, repo, fmt.Sprintf("actions/runs?head_sha=%s&per_page=100", sha))
	if err != nil {
		return nil, fmt.Errorf("listing workflow runs: %w", err)
	}
	pages := make([]countedPage[run], 0, len(replies))
	for _, page := range replies {
		pages = append(pages, countedPage[run]{page.TotalCount, page.WorkflowRuns})
	}
	runs, err := collectCounted(pages)
	if err != nil {
		return nil, fmt.Errorf("listing workflow runs: %w", err)
	}
	suites := make(map[int64]workflowSuite)
	newest := make(map[string]int64)
	for _, r := range runs {
		if r.WorkflowID == 0 || r.Event == "" || r.CheckSuiteID == 0 || r.RunNumber <= 0 {
			return nil, fmt.Errorf("listing workflow runs: an entry is missing its workflow, event, suite or number")
		}
		suite := workflowSuite{source: fmt.Sprintf("workflow %d on %s", r.WorkflowID, r.Event), event: r.Event, number: r.RunNumber}
		if known, ok := suites[r.CheckSuiteID]; ok && known != suite {
			return nil, fmt.Errorf("listing workflow runs: suite %d belongs to both %s and %s", r.CheckSuiteID, known.source, suite.source)
		}
		suites[r.CheckSuiteID] = suite
		newest[suite.source] = max(newest[suite.source], suite.number)
	}
	for id, suite := range suites {
		suite.replaced = suite.number < newest[suite.source]
		suites[id] = suite
	}
	return suites, nil
}

// latestChecks keeps the newest run per app, name and source, as `gh pr
// checks` does, so a check that failed and was run again counts by its new
// result.
func latestChecks(checks []restCheck) []restCheck {
	runs := make(map[string][]restCheck)
	var order []string
	for _, check := range checks {
		key := fmt.Sprintf("%d\x00%s\x00%s", check.appID, check.Name, check.source)
		if _, seen := runs[key]; !seen {
			order = append(order, key)
		}
		runs[key] = append(runs[key], check)
	}
	var kept []restCheck
	for _, key := range order {
		kept = append(kept, newestRuns(runs[key])...)
	}
	return kept
}

// newestRuns picks what counts among the runs of one check. Unfinished runs
// always win: each is either the newest or not yet decided. Runs that share the
// newest start time, or have none, all count, since none of them is known to
// be older.
//
// A run whose workflow run was replaced counts only when the newer one has not
// come to this check, however late its job started or if it still waits.
func newestRuns(runs []restCheck) []restCheck {
	if current := slices.DeleteFunc(slices.Clone(runs), func(run restCheck) bool { return run.replaced }); len(current) > 0 {
		runs = current
	}
	var newest time.Time
	var unfinished []restCheck
	for _, run := range runs {
		if !run.completed {
			unfinished = append(unfinished, run)
		}
		if run.started.After(newest) {
			newest = run.started
		}
	}
	if len(unfinished) > 0 {
		return unfinished
	}
	var kept []restCheck
	for _, run := range runs {
		if run.started.IsZero() || run.started.Equal(newest) {
			kept = append(kept, run)
		}
	}
	return kept
}

func restStatuses(ctx context.Context, repo, sha string) ([]restCheck, error) {
	type status struct {
		Context   string `json:"context"`
		State     string `json:"state"`
		TargetURL string `json:"target_url"`
	}
	type reply struct {
		TotalCount *int     `json:"total_count"`
		Statuses   []status `json:"statuses"`
	}
	replies, err := restPages[reply](ctx, repo, fmt.Sprintf("commits/%s/status?per_page=100", sha))
	if err != nil {
		return nil, fmt.Errorf("listing commit statuses: %w", err)
	}
	pages := make([]countedPage[status], 0, len(replies))
	for _, page := range replies {
		pages = append(pages, countedPage[status]{page.TotalCount, page.Statuses})
	}
	statuses, err := collectCounted(pages)
	if err != nil {
		return nil, fmt.Errorf("listing commit statuses: %w", err)
	}
	checks := make([]restCheck, 0, len(statuses))
	for _, s := range statuses {
		if s.Context == "" || s.State == "" {
			return nil, fmt.Errorf("listing commit statuses: an entry is missing its context or state")
		}
		checks = append(checks, restCheck{
			Name: s.Context, State: strings.ToUpper(s.State), Link: s.TargetURL, isStatus: true,
		})
	}
	return checks, nil
}

// restClassicRequiredChecks reads classic branch protection from the branch
// itself. The protection endpoint wants an administrator's token, which a cloud
// session does not hold; the branch carries the same contexts for any reader.
func restClassicRequiredChecks(ctx context.Context, repo, branch string) (requiredCheckPolicy, error) {
	var reply struct {
		Name       string `json:"name"`
		Protection *struct {
			Enabled              *bool           `json:"enabled"`
			RequiredStatusChecks json.RawMessage `json:"required_status_checks"`
		} `json:"protection"`
	}
	if err := restGet(ctx, &reply, repo, "branches/"+url.PathEscape(branch)); err != nil {
		return requiredCheckPolicy{}, fmt.Errorf("reading branch %s: %w", branch, err)
	}
	if reply.Name != branch || reply.Protection == nil || reply.Protection.Enabled == nil {
		return requiredCheckPolicy{}, fmt.Errorf("reading branch %s: reply does not say whether it has classic protection", branch)
	}
	if !*reply.Protection.Enabled {
		return newRequiredCheckPolicy(), nil
	}
	var level struct {
		EnforcementLevel string `json:"enforcement_level"`
	}
	if err := json.Unmarshal(reply.Protection.RequiredStatusChecks, &level); err != nil || level.EnforcementLevel == "" {
		return requiredCheckPolicy{}, fmt.Errorf("reading branch %s: classic protection is on but its required checks are missing", branch)
	}
	if level.EnforcementLevel == "off" {
		return newRequiredCheckPolicy(), nil
	}
	return parseClassicRequiredChecks(reply.Protection.RequiredStatusChecks)
}

// checkProviderAgreement asks GitHub whether it would merge the pull request
// now. Over GraphQL the required checks carry GitHub's own verdict; over REST
// safegit works them out from the branch policy, so a rule it did not
// understand would show only here. BEHIND passes: the freshness gate owns it.
func checkProviderAgreement(ctx context.Context, prNum int, repo string) error {
	if !RESTOnlySession() {
		return nil
	}
	state, err := prMergeStateStatus(ctx, prNum, repo)
	if err != nil {
		return err
	}
	switch state {
	case mergeStateClean, mergeStateUnstable, mergeStateBehind, "HAS_HOOKS":
		return nil
	default:
		return fmt.Errorf("every gate passed but GitHub reports merge state %s; run `pr-blockers %d --repo %s`", state, prNum, repo)
	}
}

// BuildRESTMergeArgs returns the argv for the ordinary REST merge. `sha` is the
// REST form of --match-head-commit: GitHub refuses the merge when the head has
// moved. It merges at once or not at all, where `gh pr merge --auto` may queue.
// Panics if headSHA is empty, as BuildMergeArgs does.
func BuildRESTMergeArgs(prNum int, repo, headSHA string) []string {
	if headSHA == "" {
		panic("BuildRESTMergeArgs: headSHA must not be empty — TOCTOU anchor requires a resolved SHA")
	}
	return []string{
		"gh", "api",
		"-X", "PUT",
		fmt.Sprintf("repos/%s/pulls/%d/merge", repo, prNum),
		"-f", "merge_method=squash",
		"-f", "sha=" + headSHA,
	}
}

func buildRESTRerunArgs(runID, repo string) []string {
	return []string{"gh", "api", "-X", "POST",
		fmt.Sprintf("repos/%s/actions/runs/%s/rerun-failed-jobs", repo, runID)}
}
