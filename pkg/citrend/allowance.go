package citrend

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
)

// Usage is what one private repository used this month, in Linux minutes.
// Public repositories run on GitHub's standard machines for free.
type Usage struct {
	Repo    string  `json:"repo"`
	Minutes float64 `json:"linux_minutes"`
	// LastDay is the use of the last 24 hours. Work comes in bursts, and a
	// monthly average sees a burst only when the allowance is gone.
	LastDay float64 `json:"last_day_linux_minutes"`
}

// Billed is a run's machine time as GitHub charges it: each job rounds up to a
// whole minute before its machine's rate applies. The owner's machines are free.
func (r Run) Billed() float64 {
	total := 0.0
	for _, j := range r.Jobs {
		if j.OS == SelfHosted {
			continue
		}
		total += math.Ceil(j.minutes()) * weight(j.OS)
	}
	return total
}

// Allowance warns when the month's use will pass what the account includes.
// The allowance belongs to the account, so every private repository shares it.
func Allowance(used []Usage, now time.Time, included float64) (Finding, bool) {
	const day = 24.0
	total, lastDay := 0.0, 0.0
	for _, u := range used {
		total += u.Minutes
		lastDay += u.LastDay
	}
	start := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
	elapsed := now.Sub(start).Hours()
	left := start.AddDate(0, 1, 0).Sub(now).Hours()
	// One busy day early in the month says little, so a third of the allowance
	// has to be gone first.
	if included <= 0 || total < included/3 {
		return Finding{}, false
	}
	hourly := max(total/max(elapsed, 1), lastDay/day)
	projected := total + hourly*left
	if projected <= included {
		return Finding{}, false
	}
	used = slices.SortedFunc(slices.Values(used), func(a, b Usage) int {
		return cmp.Or(cmp.Compare(b.Minutes, a.Minutes), cmp.Compare(a.Repo, b.Repo))
	})
	parts := make([]string, 0, len(used))
	for _, u := range used {
		parts = append(parts, fmt.Sprintf("%s %.0f%%", u.Repo, 100*u.Minutes/total))
	}
	state := fmt.Sprintf("will be used up around %s at the current pace", now.Add(time.Duration((included-total)/hourly*float64(time.Hour))).Format("January 2"))
	if total >= 0.95*included { // the total is an estimate
		state = "is used up or nearly so, and after that new checks don't start unless the account pays for more"
	}
	return Finding{
		Kind: KindAllowance, Now: projected, Before: included,
		Summary: fmt.Sprintf("this month's included check time %s (share: %s)", state, strings.Join(parts, ", ")),
		Next:    "Cut runs that repeat work first. Paying for more is the owner's choice.",
	}, true
}
