package main

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

// Followup is a merged pull request whose code a later fix had to change.
type Followup struct {
	PR      int    `json:"pr"`
	Subject string `json:"subject"`
	// FixedBy lists the pull requests that fixed it, earliest first.
	FixedBy []int `json:"fixed_by"`
	// DaysToFix is how long the first fix took to land.
	DaysToFix float64 `json:"days_to_fix"`
}

// Cohort is every pull request merged in [From, To).
type Cohort struct {
	From      time.Time  `json:"from"`
	To        time.Time  `json:"to"`
	Merged    int        `json:"merged"`
	Followups []Followup `json:"followups"`
	// Rate is len(Followups) / Merged, or null when nothing merged.
	Rate *float64 `json:"rate"`
}

// Report compares the newest cohort that has had time to settle with the one
// before it.
type Report struct {
	Ref        string  `json:"ref"`
	SettleDays float64 `json:"settle_days"`
	Current    Cohort  `json:"current"`
	Previous   Cohort  `json:"previous"`
}

// blameWorkers bounds how many fixes are traced at once.
const blameWorkers = 4

// minShare is the part of a fix's replaced lines that must come from a pull
// request before the fix counts against it. A sweeping change labelled "fix"
// touches a line or two of many earlier ones without repairing them. Over the 19
// pairs found from August to December 2026, real repairs replaced 25% or more
// from the pull request they fixed, and incidental ones 8% or less.
const minShare = 0.2

// buildReport measures how often merged work needed a follow-up fix.
//
// Both cohorts end at least settle before now, so every pull request in them has
// had the same time to go wrong. Counting newer ones would make the latest work
// look better simply for being recent.
func buildReport(ctx context.Context, dir, ref string, now time.Time, window, settle time.Duration) (Report, error) {
	currentTo := now.Add(-settle)
	currentFrom := currentTo.Add(-window)
	previousFrom := currentFrom.Add(-window)

	repo, err := openRepo(ctx, dir)
	if err != nil {
		return Report{}, err
	}
	if err := repo.requireFullHistory(ctx); err != nil {
		return Report{}, err
	}
	changes, err := repo.changesSince(ctx, ref, previousFrom)
	if err != nil {
		return Report{}, err
	}
	fixes, err := traceFixes(ctx, repo, changes, settle)
	if err != nil {
		return Report{}, err
	}
	return Report{
		Ref:        ref,
		SettleDays: days(settle),
		Current:    buildCohort(changes, fixes, currentFrom, currentTo),
		Previous:   buildCohort(changes, fixes, previousFrom, currentFrom),
	}, nil
}

// traceFixes maps each merged pull request's commit to the later fixes that
// changed its lines within settle.
func traceFixes(ctx context.Context, repo gitRepo, changes []change, settle time.Duration) (map[string][]change, error) {
	merged := make(map[string]change)
	for _, c := range changes {
		if c.PR != 0 && !c.isBot() {
			merged[c.Commit] = c
		}
	}

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var (
		mu    sync.Mutex
		wg    sync.WaitGroup
		slots = make(chan struct{}, blameWorkers)
		fixes = make(map[string][]change)
	)
	for _, fix := range changes {
		if fix.PR == 0 || fix.Root || !fix.isRepair() {
			continue
		}
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			origins, err := originsOf(ctx, repo, fix)
			if err != nil {
				cancel(fmt.Errorf("tracing #%d: %w", fix.PR, err))
				return
			}
			mu.Lock()
			defer mu.Unlock()
			for _, commit := range origins {
				origin, ok := merged[commit]
				if !ok {
					continue
				}
				// A fix always comes after what it repairs, so a negative gap
				// means one of the two dates is wrong and the gap says nothing.
				if gap := fix.At.Sub(origin.At); gap >= 0 && gap <= settle {
					fixes[commit] = append(fixes[commit], fix)
				}
			}
		})
	}
	wg.Wait()
	return fixes, context.Cause(ctx)
}

// originsOf returns the commits a fix repairs: those that wrote at least minShare
// of the lines it replaced.
func originsOf(ctx context.Context, repo gitRepo, fix change) ([]string, error) {
	replaced, err := repo.replacedLines(ctx, fix.Commit)
	if err != nil {
		return nil, err
	}
	total := 0
	written := make(map[string]int)
	for path, lines := range replaced {
		counts, err := repo.lastTouchedBy(ctx, fix.Commit, path, lines)
		if err != nil {
			return nil, err
		}
		for commit, n := range counts {
			written[commit] += n
			total += n
		}
	}
	var origins []string
	for commit, n := range written {
		if float64(n) >= minShare*float64(total) {
			origins = append(origins, commit)
		}
	}
	return origins, nil
}

func buildCohort(changes []change, fixes map[string][]change, from, to time.Time) Cohort {
	cohort := Cohort{From: from, To: to, Followups: []Followup{}}
	for _, c := range changes {
		if c.PR == 0 || c.isBot() || c.At.Before(from) || !c.At.Before(to) {
			continue
		}
		cohort.Merged++
		later := slices.Clone(fixes[c.Commit])
		if len(later) == 0 {
			continue
		}
		slices.SortFunc(later, func(a, b change) int {
			return cmp.Or(a.At.Compare(b.At), cmp.Compare(a.PR, b.PR))
		})
		followup := Followup{PR: c.PR, Subject: c.Subject, DaysToFix: days(later[0].At.Sub(c.At))}
		for _, fix := range later {
			followup.FixedBy = append(followup.FixedBy, fix.PR)
		}
		cohort.Followups = append(cohort.Followups, followup)
	}
	if cohort.Merged > 0 {
		rate := float64(len(cohort.Followups)) / float64(cohort.Merged)
		cohort.Rate = &rate
	}
	return cohort
}

func days(d time.Duration) float64 { return d.Hours() / 24 }

// markdown renders the report for a person, or for a workflow run's summary.
func (r Report) markdown() string {
	var b strings.Builder
	fmt.Fprintf(&b, "## Merge outcomes\n\n%s\n\n%s\n", r.Current.sentence(r.SettleDays), "Before that: "+r.Previous.sentence(r.SettleDays))
	if len(r.Current.Followups) > 0 {
		b.WriteString("\n| Merged | Fixed by | First fix after |\n| --- | --- | --- |\n")
		for _, f := range r.Current.Followups {
			fixes := make([]string, len(f.FixedBy))
			for i, pr := range f.FixedBy {
				fixes[i] = fmt.Sprintf("#%d", pr)
			}
			fmt.Fprintf(&b, "| %s | %s | %.1f days |\n", strings.ReplaceAll(f.Subject, "|", `\|`), strings.Join(fixes, ", "), f.DaysToFix)
		}
	}
	fmt.Fprintf(&b, "\nInferred from git: a pull request counts when at least %.0f%% of the code a later `fix` or `revert` replaced was its own. A fix that only adds lines can't be traced.\n", minShare*100)
	return b.String()
}

func (c Cohort) sentence(settleDays float64) string {
	period := c.From.Format("Jan 2") + " to " + c.To.Format("Jan 2")
	if c.Rate == nil {
		return "No pull requests merged from " + period + "."
	}
	return fmt.Sprintf("%d of the %d pull requests merged from %s (%.0f%%) needed a follow-up fix within %g days.",
		len(c.Followups), c.Merged, period, *c.Rate*100, settleDays)
}
