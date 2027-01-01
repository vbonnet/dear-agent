package benchmarks

import (
	"cmp"
	"math"
	"slices"
	"time"
)

// Standing is how one combination of tool, model and effort did on the tasks
// of one role, over any number of runs.
type Standing struct {
	Role    string `json:"role,omitempty"`
	Harness string `json:"harness,omitempty"`
	Model   string `json:"model"`
	Effort  string `json:"effort,omitempty"`
	Mode    Mode   `json:"mode"`
	// Tasks counts the different tasks tried.
	Tasks  int `json:"tasks"`
	Solved int `json:"solved"`
	// Graded is the attempts that got a verdict; Errored the ones that broke
	// down first and say nothing about the model.
	Graded       int           `json:"graded"`
	Errored      int           `json:"errored"`
	SolveRate    float64       `json:"solve_rate"` // Solved / Graded
	CostUSD      float64       `json:"cost_usd"`
	CostUnknown  int           `json:"cost_unknown,omitempty"` // attempts whose cost is unknown; above 0, CostUSD is too low
	CostPerSolve *float64      `json:"cost_per_solve"`         // nil when nothing was solved or a cost is unknown
	TokensIn     int           `json:"tokens_in"`
	TokensOut    int           `json:"tokens_out"`
	AvgDuration  time.Duration `json:"avg_duration_ns"` // per graded attempt
}

// Standings ranks the combinations in runs, role by role: the highest solve
// rate first and, between equals, the cheapest per solved attempt. One with a
// cost that is unknown comes after those equals. The runs, none of them nil,
// have to be of one suite, since their solve rates are pooled.
func Standings(runs []*Results) []Standing {
	type key struct {
		role, harness, model, effort string
		mode                         Mode
	}
	table := make(map[key]*Standing)
	tasks := make(map[key]map[string]bool)
	durations := make(map[key]time.Duration)
	for _, run := range runs {
		for _, t := range attempts(run.Tasks) {
			k := key{t.Role, run.Harness, run.Model, run.Effort, run.Mode}
			if table[k] == nil {
				table[k] = &Standing{Role: k.role, Harness: k.harness, Model: k.model, Effort: k.effort, Mode: k.mode}
				tasks[k] = make(map[string]bool)
			}
			s := table[k]
			s.CostUSD += t.CostUSD
			if t.CostUnknown {
				s.CostUnknown++
			}
			s.TokensIn += t.TokensIn
			s.TokensOut += t.TokensOut
			tasks[k][t.TaskID] = true
			if t.Error != "" {
				s.Errored++
				continue
			}
			s.Graded++
			durations[k] += t.Duration
			if t.Solved {
				s.Solved++
			}
		}
	}
	standings := make([]Standing, 0, len(table))
	for k, s := range table {
		s.Tasks = len(tasks[k])
		if s.Graded > 0 {
			s.SolveRate = float64(s.Solved) / float64(s.Graded)
			s.AvgDuration = durations[k] / time.Duration(s.Graded)
		}
		if s.Solved > 0 && s.CostUnknown == 0 {
			perSolve := s.CostUSD / float64(s.Solved)
			s.CostPerSolve = &perSolve
		}
		standings = append(standings, *s)
	}
	slices.SortFunc(standings, func(a, b Standing) int {
		return cmp.Or(
			cmp.Compare(a.Role, b.Role), cmp.Compare(b.SolveRate, a.SolveRate), cmp.Compare(costOrInf(a), costOrInf(b)),
			cmp.Compare(a.Harness, b.Harness), cmp.Compare(a.Model, b.Model), cmp.Compare(a.Effort, b.Effort), cmp.Compare(a.Mode, b.Mode),
		)
	})
	return standings
}

func costOrInf(s Standing) float64 {
	if s.CostPerSolve == nil {
		return math.Inf(1)
	}
	return *s.CostPerSolve
}
