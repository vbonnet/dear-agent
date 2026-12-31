package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/vbonnet/dear-agent/pkg/cihealth"
)

// The triage agent's exit status says that it ran, not that it produced
// anything. Between August and November 2026 its tool calls were denied, it
// exited successfully after a few turns, and the queue label came off incidents
// nobody had diagnosed. Seven of them then sat open for up to four months under
// more than a thousand "Still red" comments each. So the queue is driven by the
// one outcome that matters: a diagnosis on the brief.

const (
	// triageLogin is the account the triage agent comments as.
	triageLogin = "claude[bot]"
	// sweepLogin is the account this command comments as in the workflow.
	// Markers and run links count only from here, because anyone can comment on
	// a public issue.
	sweepLogin = "github-actions[bot]"

	// diagnosisMarker opens a triage comment that establishes what broke. The
	// agent also comments when it could not tell, and that must not take the
	// incident off the queue. The workflow's prompt asks for this exact line.
	diagnosisMarker = "<!-- main-health-triage: diagnosis -->"
	// reopenedMarker opens the comment that starts a new episode of a closed
	// incident.
	reopenedMarker = "<!-- main-health-triage: reopened -->"
	// noDiagnosisMarker records one dispatch that ended without a diagnosis.
	noDiagnosisMarker = "<!-- main-health-triage: no-diagnosis -->"

	// diagnosisShelfLife is how long a diagnosis stands for an incident that is
	// still red. After it, the logs it cites have moved on and the incident is
	// queued again.
	diagnosisShelfLife = 30 * 24 * time.Hour

	// An incident whose dispatches keep ending without a diagnosis is passed
	// over after maxUndiagnosedDispatches in undiagnosedWindow, so it cannot
	// hold the queue against the incidents behind it.
	maxUndiagnosedDispatches = 3
	undiagnosedWindow        = 7 * 24 * time.Hour
)

// issueComment is the part of an incident comment the queue decisions read.
type issueComment struct {
	Login     string    `json:"login"`
	CreatedAt time.Time `json:"created_at"`
	Body      string    `json:"body"`
}

// commentsSince reads an incident's comments from one point in time on, or
// all of them when since is zero. The second return value is false when they
// could not be read, which callers must not treat as "there are none".
func commentsSince(repo string, number int, since time.Time, stderr io.Writer) ([]issueComment, bool) {
	endpoint := fmt.Sprintf("repos/%s/issues/%d/comments?per_page=100", repo, number)
	if !since.IsZero() {
		endpoint += "&since=" + since.UTC().Format(time.RFC3339)
	}
	out, ok := gh(stderr, "api", "--paginate", endpoint,
		"--jq", ".[] | {login: .user.login, created_at, body}")
	if !ok {
		return nil, false
	}
	comments, err := decodeComments(out)
	if err != nil {
		fmt.Fprintf(stderr, "ci-escape-analysis: decoding comments on #%d: %v\n", number, err)
		return nil, false
	}
	return comments, true
}

// decodeComments reads the stream of JSON objects gh prints, one per comment
// across every page.
func decodeComments(out []byte) ([]issueComment, error) {
	var comments []issueComment
	decoder := json.NewDecoder(bytes.NewReader(out))
	for {
		var c issueComment
		err := decoder.Decode(&c)
		if errors.Is(err, io.EOF) {
			return comments, nil
		}
		if err != nil {
			return nil, err
		}
		comments = append(comments, c)
	}
}

// currentEpisode leaves out everything up to the last time the sweep reopened
// the incident. The same check failing again later is a new failure, so neither
// an earlier diagnosis nor earlier attempts say anything about it.
func currentEpisode(comments []issueComment) []issueComment {
	for i, c := range slices.Backward(comments) {
		if c.Login == sweepLogin && strings.HasPrefix(c.Body, reopenedMarker) {
			return comments[i+1:]
		}
	}
	return comments
}

// diagnosedSince reports whether the triage agent posted a diagnosis at or after
// since.
func diagnosedSince(comments []issueComment, since time.Time) bool {
	for _, c := range comments {
		if c.Login == triageLogin && !c.CreatedAt.Before(since) &&
			strings.HasPrefix(strings.TrimSpace(c.Body), diagnosisMarker) {
			return true
		}
	}
	return false
}

// runReported reports whether the sweep already commented about this run.
func runReported(comments []issueComment, runURL string) bool {
	for _, c := range comments {
		if c.Login == sweepLogin && runURL != "" && strings.Contains(c.Body, "("+runURL+")") {
			return true
		}
	}
	return false
}

// attributionPending reports whether the current episode's opening brief was
// about runURL and carried no ci-escape marker, and nothing the sweep posted
// in the episode since carries one. Only then may an update attribute the
// escape. A later run's head merely inherited the failure, and an opener the
// sweep cannot read is not proof that attribution is missing. It reads the
// whole comment history, not the diagnosis window: an incident can stay red
// longer than that, and a marker or reopening comment that aged out of the
// window would otherwise be missed.
func attributionPending(repo string, number int, runURL string, stderr io.Writer) bool {
	if runURL == "" {
		return false
	}
	comments, ok := commentsSince(repo, number, time.Time{}, stderr)
	if !ok {
		return false
	}
	for _, c := range currentEpisode(comments) {
		if c.Login == sweepLogin && cihealth.HasEscapeMarker(c.Body) {
			return false
		}
	}
	opener, ok := episodeOpener(repo, number, comments, stderr)
	return ok && strings.Contains(opener, "("+runURL+")") && !cihealth.HasEscapeMarker(opener)
}

// episodeOpener returns the brief that opened the current episode: the
// sweep's last reopening comment, or else the issue's own body.
func episodeOpener(repo string, number int, comments []issueComment, stderr io.Writer) (string, bool) {
	for _, c := range slices.Backward(comments) {
		if c.Login == sweepLogin && strings.HasPrefix(c.Body, reopenedMarker) {
			return c.Body, true
		}
	}
	out, ok := gh(stderr, "api", fmt.Sprintf("repos/%s/issues/%d", repo, number), "--jq", ".body")
	return string(out), ok
}

// undiagnosedDispatches counts dispatches since a point in time that ended
// without a diagnosis.
func undiagnosedDispatches(comments []issueComment, since time.Time) int {
	count := 0
	for _, c := range comments {
		if c.Login == sweepLogin && !c.CreatedAt.Before(since) && strings.Contains(c.Body, noDiagnosisMarker) {
			count++
		}
	}
	return count
}

// updateOpenIncident brings an incident that is still red up to date. It queues
// one nobody has diagnosed recently, takes a diagnosed one off the queue in case
// the acknowledgement that should have done so failed, and comments only when there is a failing
// run the incident does not mention yet: the sweep runs several times a day, and
// a comment per sweep buries the diagnosis it exists to collect. The recomputed
// brief goes along folded up, because the classification and the ROI that the
// triage agent works from can differ from one failing run to the next.
func updateOpenIncident(repo string, number int, retro cihealth.Retro, run mainRun, stderr io.Writer) error {
	now := time.Now()
	comments, known := commentsSince(repo, number, now.Add(-diagnosisShelfLife), stderr)

	if known {
		action, flag := "queueing undiagnosed incident", "--add-label"
		if diagnosedSince(currentEpisode(comments), now.Add(-diagnosisShelfLife)) {
			action, flag = "clearing the queue label", "--remove-label"
		}
		if err := runGH(action, stderr, "issue", "edit", fmt.Sprint(number), "--repo", repo, flag, queuedLabel); err != nil {
			return err
		}
	}
	// The brief that opened this episode may have gone out without a marker
	// because finding the pull request or proving the onset failed that time.
	// Once a later sweep proves it for that same run, the attribution is
	// posted, once, even though the run was already reported.
	attribute := known && retro.EscapeMarker() != "" && attributionPending(repo, number, run.URL, stderr)
	// Unreadable comments are not proof that this run was reported, and a
	// repeated comment costs less than a lost one.
	if known && !attribute && runReported(comments, run.URL) {
		return nil
	}
	lead := "Still red at"
	if attribute {
		lead = "Onset now established for the run that opened this incident, red at"
	} else {
		// Otherwise a check that stays red is attributed once, by the brief
		// that opened (or reopened) the incident. This run's head is just the
		// latest merge to inherit the failure, so the update carries no
		// ci-escape marker: otherwise every later pull request would be
		// blamed for it.
		retro.PRNumber = 0
	}
	body := fmt.Sprintf("%s [`%s`](%s). Classification: `%s`.\n\n<details>\n<summary>Brief for this run</summary>\n\n%s\n\n</details>",
		lead, shortSHA(run.HeadSHA), run.URL, retro.Finding.Class, retro.Body())
	return runGH("commenting on incident", stderr, "issue", "comment", fmt.Sprint(number), "--repo", repo, "--body", body)
}

// queuedIncident is an open incident waiting for the triage agent.
type queuedIncident struct {
	Number int    `json:"number"`
	Title  string `json:"title"`
}

// nextIncident returns the first queued incident that has not used up its
// undiagnosed dispatches. attempts reports ok=false when it cannot tell, and
// that incident stays eligible.
func nextIncident(queued []queuedIncident, attempts func(number int) (count int, ok bool), stdout io.Writer) (queuedIncident, bool) {
	for _, incident := range queued {
		if count, ok := attempts(incident.Number); ok && count >= maxUndiagnosedDispatches {
			fmt.Fprintf(stdout, "Passing over #%d: %d dispatches without a diagnosis in the last week\n", incident.Number, count)
			continue
		}
		return incident, true
	}
	return queuedIncident{}, false
}

// acknowledge closes out one triage dispatch by its outcome. A diagnosis takes
// the incident off the queue. Anything else leaves it queued and records the
// attempt.
func acknowledge(repo string, number int, dispatchedAt time.Time, stdout, stderr io.Writer) error {
	comments, known := commentsSince(repo, number, dispatchedAt, stderr)
	if !known {
		return fmt.Errorf("could not read #%d, so it stays queued", number)
	}
	if diagnosedSince(comments, dispatchedAt) {
		return runGH("clearing the queue label", stderr, "issue", "edit", fmt.Sprint(number),
			"--repo", repo, "--remove-label", queuedLabel)
	}
	fmt.Fprintf(stdout, "::warning::The triage agent posted no diagnosis on #%d, so the incident stays queued.\n", number)
	body := fmt.Sprintf("%s\nThe triage agent finished without posting a diagnosis, so this incident stays queued. After %d of these in a week it waits until older ones age out, so other incidents get their turn.",
		noDiagnosisMarker, maxUndiagnosedDispatches)
	return runGH("recording the undiagnosed dispatch", stderr, "issue", "comment", fmt.Sprint(number), "--repo", repo, "--body", body)
}

// runAcknowledge is the command-line form of acknowledge.
func runAcknowledge(repo string, number int, dispatchedAt string, stdout, stderr io.Writer) int {
	at, err := time.Parse(time.RFC3339, dispatchedAt)
	if err != nil {
		fmt.Fprintf(stderr, "ci-escape-analysis: -acknowledge needs -dispatched-at as an RFC 3339 time: %v\n", err)
		return 2
	}
	if err := acknowledge(repo, number, at, stdout, stderr); err != nil {
		fmt.Fprintf(stderr, "ci-escape-analysis: %v\n", err)
		return 1
	}
	return 0
}
