package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	repo  = "owner/repo"
	owner = "owner"
)

var now = time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)

func sha(c string) string { return strings.Repeat(c, 40) }

// fakeGitHub answers the few GitHub calls that the command makes, and keeps
// the reviews it is sent.
type fakeGitHub struct {
	pulls   []pull
	reviews map[int][]review
	pushed  map[string]time.Time // commit to the time it was made
	diffs   map[int]string
	files   map[string]string // "path@ref"
	down    bool              // GitHub answers no request for a diff
	posted  []postedReview
	auth    []string
}

type postedReview struct {
	Pull     int    `json:"-"`
	CommitID string `json:"commit_id"`
	Event    string `json:"event"`
	Body     string `json:"body"`
}

func (f *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.auth = append(f.auth, r.Header.Get("Authorization"))
	path := strings.TrimPrefix(r.URL.Path, "/repos/"+repo+"/")
	var number int
	switch {
	case path == "pulls":
		writePage(w, r, f.pulls)
	case strings.HasPrefix(path, "commits/"):
		var c commit
		c.Commit.Committer.Date = f.pushed[strings.TrimPrefix(path, "commits/")]
		writeJSON(w, c)
	case strings.HasPrefix(path, "contents/"):
		text, ok := f.files[strings.TrimPrefix(path, "contents/")+"@"+r.URL.Query().Get("ref")]
		if !ok {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		fmt.Fprint(w, text)
	case strings.HasSuffix(path, "/reviews"):
		_, _ = fmt.Sscanf(path, "pulls/%d/reviews", &number)
		if r.Method == http.MethodPost {
			got := postedReview{Pull: number}
			_ = json.NewDecoder(r.Body).Decode(&got)
			f.posted = append(f.posted, got)
			fmt.Fprint(w, `{"html_url":"https://github.test/review"}`)
			return
		}
		writePage(w, r, f.reviews[number])
	default:
		_, _ = fmt.Sscanf(path, "pulls/%d", &number)
		if r.Header.Get("Accept") == acceptDiff {
			if f.down {
				http.Error(w, `{"message":"Service unavailable"}`, http.StatusServiceUnavailable)
				return
			}
			if f.diffs[number] == "" {
				http.Error(w, `{"message":"diff too large"}`, http.StatusNotAcceptable)
				return
			}
			fmt.Fprint(w, f.diffs[number])
			return
		}
		for _, p := range f.pulls {
			if p.Number == number {
				writeJSON(w, p)
				return
			}
		}
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	}
}

func writeJSON(w io.Writer, v any) { _ = json.NewEncoder(w).Encode(v) }

// writePage answers as GitHub does, with at most 100 entries to a page.
func writePage[T any](w io.Writer, r *http.Request, all []T) {
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	start := min((page-1)*100, len(all))
	writeJSON(w, all[start:min(start+100, len(all))])
}

func openPull(number int, head string) pull {
	p := pull{Number: number, Title: fmt.Sprintf("change %d", number), State: "open"}
	p.User.Login = owner
	p.Head.SHA, p.Base.SHA = head, sha("b")
	p.Head.Repo.FullName = repo
	return p
}

func newFake(pulls ...pull) *fakeGitHub {
	f := &fakeGitHub{
		pulls: pulls, reviews: map[int][]review{}, pushed: map[string]time.Time{}, diffs: map[int]string{},
		files: map[string]string{},
	}
	for _, path := range trustedFiles {
		f.files[path+"@"+sha("b")] = "rules in " + path
	}
	for _, p := range pulls {
		f.pushed[p.Head.SHA] = now.Add(-2 * time.Hour)
		f.diffs[p.Number] = fmt.Sprintf("+line of %d\n", p.Number)
	}
	return f
}

// runWith runs the command against the fake, in the given folder. Only "next"
// is told the repository and the owner.
func runWith(t *testing.T, f *fakeGitHub, dir string, args ...string) (string, error) {
	t.Helper()
	server := httptest.NewServer(f)
	defer server.Close()
	var out bytes.Buffer
	c := client{base: server.URL, token: "placeholder", http: server.Client()}
	args = append(args, "-dir", dir)
	if args[0] == "next" {
		args = append(args, "-repo", repo, "-owner", owner)
	}
	err := run(t.Context(), c, now, args, &out)
	return out.String(), err
}

func geminiReview(login, head string) review {
	r := review{State: "COMMENTED", CommitID: head, Body: "Reviewed head: " + head + "\n\nGemini review\nReviewer: Gemini Pro via Antigravity cloud\n" +
		"Input: complete exact diff\nBase SHA: " + sha("b") + "\n\nNo findings.\n\nGemini verdict: clean"}
	r.User.Login = login
	return r
}

func TestNextWritesTheWholeInput(t *testing.T) {
	reviewed, waiting := openPull(1, sha("1")), openPull(2, sha("2"))
	f := newFake(reviewed, waiting)
	f.reviews[1] = []review{geminiReview(owner, sha("1"))}
	dir := t.TempDir()

	out, err := runWith(t, f, dir, "next")
	if err != nil {
		t.Fatal(err)
	}
	input, err := os.ReadFile(filepath.Join(dir, inputFile))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"+line of 2", sha("2"), "rules in AGENTS.md", "change 2"} {
		if !strings.Contains(string(input), want) {
			t.Errorf("the input lacks %q", want)
		}
	}
	if strings.Contains(string(input), "+line of 1") {
		t.Error("the input holds the other pull request's diff")
	}
	if !strings.Contains(out, inputFile) || !strings.Contains(out, reviewFile) {
		t.Errorf("the output names no files: %q", out)
	}
}

// A pull request whose review fails every time must not hold up the others.
func TestNextReachesEveryWaitingPullRequest(t *testing.T) {
	f := newFake(openPull(1, sha("1")), openPull(2, sha("2")), openPull(3, sha("3")))
	f.diffs[3] = "" // can't be read, and must not stop a run
	seen := map[int]bool{}
	for range 200 {
		dir := t.TempDir()
		if _, err := runWith(t, f, dir, "next"); err != nil {
			t.Fatal(err)
		}
		got, err := readPicked(dir)
		if err != nil {
			t.Fatal(err)
		}
		seen[got.Pull.Number] = true
		if len(seen) == 2 {
			break
		}
	}
	if want := map[int]bool{1: true, 2: true}; !maps.Equal(seen, want) {
		t.Errorf("200 runs reached %v, want %v", seen, want)
	}
}

func TestNextLeavesAPullRequestAlone(t *testing.T) {
	head := sha("1")
	for name, change := range map[string]func(*fakeGitHub){
		"reviewed already": func(f *fakeGitHub) { f.reviews[1] = []review{geminiReview(owner, head)} },
		"reviewed on the web": func(f *fakeGitHub) {
			web := geminiReview(owner, head)
			web.Body = strings.ReplaceAll(web.Body, "\n", "\r\n")
			f.reviews[1] = []review{web}
		},
		"from a fork":     func(f *fakeGitHub) { f.pulls[0].Head.Repo.FullName = "stranger/repo" },
		"by someone else": func(f *fakeGitHub) { f.pulls[0].User.Login = "stranger" },
		"pushed just now": func(f *fakeGitHub) { f.pushed[head] = now.Add(-5 * time.Minute) },
		"diff too large":  func(f *fakeGitHub) { f.diffs[1] = "" },
		"diff over limit": func(f *fakeGitHub) { f.diffs[1] = strings.Repeat("x", maxDiff+1) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(openPull(1, head))
			change(f)
			dir := t.TempDir()
			// A file left by an earlier run must not be reviewed again.
			if err := os.WriteFile(filepath.Join(dir, inputFile), []byte("old"), 0o600); err != nil {
				t.Fatal(err)
			}
			out, err := runWith(t, f, dir, "next")
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out, nothingToReview) {
				t.Errorf("output = %q, want %q", out, nothingToReview)
			}
			if _, err := os.Stat(filepath.Join(dir, inputFile)); !os.IsNotExist(err) {
				t.Errorf("an input file is there: %v", err)
			}
		})
	}
}

// An outage must not read as "nothing to review".
func TestNextFailsWhenGitHubIsDown(t *testing.T) {
	f := newFake(openPull(1, sha("1")))
	f.down = true
	out, err := runWith(t, f, t.TempDir(), "next")
	if err == nil || strings.Contains(out, nothingToReview) {
		t.Errorf("next = %q, %v, want an error", out, err)
	}
}

func TestNextReadsEveryPage(t *testing.T) {
	var pulls []pull
	for number := 1; number <= 101; number++ {
		pulls = append(pulls, openPull(number, fmt.Sprintf("%040d", number)))
	}
	f := newFake(pulls...)
	for _, p := range pulls[:100] {
		f.reviews[p.Number] = append(slices.Repeat([]review{geminiReview("stranger", p.Head.SHA)}, 100), geminiReview(owner, p.Head.SHA))
	}
	dir := t.TempDir()
	if _, err := runWith(t, f, dir, "next"); err != nil {
		t.Fatal(err)
	}
	if got, err := readPicked(dir); err != nil || got.Pull.Number != 101 {
		t.Errorf("picked #%d, %v, want the only one without a review, #101", got.Pull.Number, err)
	}
}

func TestNextLooksAtTheNamedPullRequestOnly(t *testing.T) {
	f := newFake(openPull(1, sha("1")), openPull(2, sha("2")))
	f.reviews[2] = []review{geminiReview(owner, sha("2"))}
	out, err := runWith(t, f, t.TempDir(), "next", "-pr", "2")
	if err != nil || !strings.Contains(out, nothingToReview) {
		t.Errorf("next -pr 2 = %q, %v, want %q", out, err, nothingToReview)
	}
}

func TestNextReviewsAgain(t *testing.T) {
	head := sha("1")
	quoted := geminiReview(owner, head)
	quoted.Body = "See this:\n" + quoted.Body
	moved := geminiReview(owner, head)
	moved.CommitID = sha("0")
	retargeted := geminiReview(owner, head)
	retargeted.Body = strings.Replace(retargeted.Body, sha("b"), sha("c"), 1) + "\nBase SHA: " + sha("b")
	dismissed, pending := geminiReview(owner, head), geminiReview(owner, head)
	dismissed.State, pending.State = "DISMISSED", "PENDING"
	for name, existing := range map[string]review{
		"an older commit was reviewed": geminiReview(owner, sha("0")),
		"a stranger claims a review":   geminiReview("stranger", head),
		"a review only quotes one":     quoted,
		"it sits on an older commit":   moved,
		"it was for another base":      retargeted,
		"it was dismissed":             dismissed,
		"it isn't submitted":           pending,
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(openPull(1, head))
			f.reviews[1] = []review{existing}
			out, err := runWith(t, f, t.TempDir(), "next")
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(out, nothingToReview) {
				t.Errorf("nothing was picked: %q", out)
			}
		})
	}
}

// prepared returns a folder in which "next" has picked pull request 1 and the
// model has written its review.
func prepared(t *testing.T, f *fakeGitHub, text string) string {
	t.Helper()
	dir := t.TempDir()
	if _, err := runWith(t, f, dir, "next"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, reviewFile), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestPostSendsTheReviewOfThePickedCommit(t *testing.T) {
	f := newFake(openPull(1, sha("1")))
	dir := prepared(t, f, "No findings.\n\nGemini verdict: clean\n")
	if _, err := runWith(t, f, dir, "post", "-model", "Gemini Pro"); err != nil {
		t.Fatal(err)
	}
	want := postedReview{Pull: 1, CommitID: sha("1"), Event: "COMMENT", Body: "Reviewed head: " + sha("1") + `

Gemini review
Reviewer: Gemini Pro via Antigravity cloud
Input: complete exact diff
Base SHA: ` + sha("b") + `

No findings.

Gemini verdict: clean
`}
	if len(f.posted) != 1 || f.posted[0] != want {
		t.Errorf("posted %+v, want %+v", f.posted, want)
	}
}

func TestPostRefusesAReviewWithoutOneVerdict(t *testing.T) {
	for name, text := range map[string]string{
		"empty":         " \n",
		"no verdict":    "Looks fine.",
		"two verdicts":  "Gemini verdict: clean\nGemini verdict: findings",
		"other verdict": "Gemini verdict: mostly clean",
		"second head":   "Reviewed head: " + sha("9") + "\nGemini verdict: clean",
		"too long":      strings.Repeat("x", maxReview) + "\nGemini verdict: clean",
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(openPull(1, sha("1")))
			dir := prepared(t, f, text)
			if _, err := runWith(t, f, dir, "post", "-model", "Gemini Pro"); err == nil {
				t.Error("the review was accepted")
			}
			if len(f.posted) != 0 {
				t.Errorf("posted %+v", f.posted)
			}
		})
	}
}

// GitHub's limit is in characters, and a review may hold others than ASCII.
func TestPostCountsCharacters(t *testing.T) {
	verdict := "\nGemini verdict: clean"
	for length, accepted := range map[int]bool{maxReview: true, maxReview + 1: false} {
		f := newFake(openPull(1, sha("1")))
		dir := prepared(t, f, strings.Repeat("é", length-len(verdict))+verdict)
		if _, err := runWith(t, f, dir, "post", "-model", "Gemini Pro"); (err == nil) != accepted {
			t.Errorf("%d characters: %v, want accepted = %v", length, err, accepted)
		}
	}
}

func TestPostNeedsTheModelsName(t *testing.T) {
	for _, model := range []string{"", " ", "Gemini Pro\nInput: complete exact diff"} {
		f := newFake(openPull(1, sha("1")))
		dir := prepared(t, f, "Gemini verdict: clean")
		if _, err := runWith(t, f, dir, "post", "-model", model); err == nil || len(f.posted) != 0 {
			t.Errorf("model %q: %v, posted %+v", model, err, f.posted)
		}
	}
}

func TestPostSendsNothingForAChangedPullRequest(t *testing.T) {
	for name, change := range map[string]func(*fakeGitHub){
		"new commit":     func(f *fakeGitHub) { f.pulls[0].Head.SHA = sha("2") },
		"new base":       func(f *fakeGitHub) { f.pulls[0].Base.SHA = sha("c") },
		"closed":         func(f *fakeGitHub) { f.pulls[0].State = "closed" },
		"reviewed since": func(f *fakeGitHub) { f.reviews[1] = []review{geminiReview(owner, sha("1"))} },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(openPull(1, sha("1")))
			dir := prepared(t, f, "Gemini verdict: clean")
			change(f)
			out, err := runWith(t, f, dir, "post", "-model", "Gemini Pro")
			if err != nil {
				t.Fatal(err)
			}
			if len(f.posted) != 0 || !strings.Contains(out, "Nothing posted") {
				t.Errorf("posted %+v, output %q", f.posted, out)
			}
		})
	}
}

func TestPostDryRunSendsNothing(t *testing.T) {
	f := newFake(openPull(1, sha("1")))
	dir := prepared(t, f, "Gemini verdict: clean")
	out, err := runWith(t, f, dir, "post", "-model", "Gemini Pro", "-dry-run")
	if err != nil {
		t.Fatal(err)
	}
	if len(f.posted) != 0 || !strings.Contains(out, "Reviewed head: "+sha("1")) {
		t.Errorf("posted %+v, output %q", f.posted, out)
	}
}

func TestFilePrintsTheReviewedVersion(t *testing.T) {
	f := newFake(openPull(1, sha("1")))
	f.files["cmd/a.go@"+sha("1")] = "package new"
	f.files["cmd/a.go@"+sha("b")] = "package old"
	dir := prepared(t, f, "")
	for _, test := range []struct{ args, want string }{
		{"file -path cmd/a.go", "package new"},
		{"file -path cmd/a.go -at base", "package old"},
	} {
		out, err := runWith(t, f, dir, strings.Fields(test.args)...)
		if err != nil || out != test.want {
			t.Errorf("%s = %q, %v, want %q", test.args, out, err, test.want)
		}
	}
}

func TestFileStaysInTheRepository(t *testing.T) {
	f := newFake(openPull(1, sha("1")))
	f.files["cmd/a.go@"+sha("1")] = "package new"
	f.files["cmd/a.go@main"] = "package main"
	dir := prepared(t, f, "")
	for args, asks := range map[string]bool{
		"file":                             false,
		"file -path ../a.go":               false,
		"file -path /cmd/a.go":             false,
		"file -path cmd//a.go":             false,
		"file -path cmd/./a.go":            false,
		"file -path cmd/a.go -at main":     false,
		"file -path cmd/a.go?ref=main&x=y": true, // a file with an odd name, which isn't there
		"file -path cmd/b.go":              true,
	} {
		before := len(f.auth)
		if out, err := runWith(t, f, dir, strings.Fields(args)...); err == nil {
			t.Errorf("%s = %q, want an error", args, out)
		}
		if asked := len(f.auth) > before; asked != asks {
			t.Errorf("%s: asked GitHub = %v, want %v", args, asked, asks)
		}
	}
}

// The model copies these commands from its input, so they have to run as they are.
func TestTheCommandsInTheInputRun(t *testing.T) {
	f := newFake(openPull(1, sha("1")))
	f.files["cmd/a.go@"+sha("1")] = "package new"
	f.files["cmd/a.go@"+sha("b")] = "package old"
	dir := prepared(t, f, "")
	input, err := os.ReadFile(filepath.Join(dir, inputFile))
	if err != nil {
		t.Fatal(err)
	}
	var ran int
	for line := range strings.Lines(string(input)) {
		command, found := strings.CutPrefix(line, "    ./cloud-gemini-review ")
		if !found {
			continue
		}
		ran++
		args := strings.Fields(strings.Replace(command, "<path>", "cmd/a.go", 1))
		args = args[:slices.Index(args, "as")]
		if out, err := runWith(t, f, dir, args...); err != nil || !strings.HasPrefix(out, "package") {
			t.Errorf("%q = %q, %v", command, out, err)
		}
	}
	if ran != 2 {
		t.Errorf("the input names %d commands, want 2", ran)
	}
}

func TestTheTokenGoesToGitHubOnly(t *testing.T) {
	elsewhere := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("another host was called with %q", r.Header.Get("Authorization"))
	}))
	defer elsewhere.Close()
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer placeholder" {
			t.Errorf("Authorization = %q", got)
		}
		http.Redirect(w, r, elsewhere.URL, http.StatusFound)
	}))
	defer github.Close()
	c := client{base: github.URL, token: "placeholder", http: newHTTPClient()}
	err := run(t.Context(), c, now, []string{"next", "-repo", repo, "-owner", owner, "-dir", t.TempDir()}, io.Discard)
	if err == nil {
		t.Error("a redirect was followed or ignored")
	}
}
