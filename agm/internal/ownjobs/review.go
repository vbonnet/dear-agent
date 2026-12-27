package ownjobs

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"regexp"
	"slices"
)

// reviewFile is where a review job's prompt asks for the findings.
const reviewFile = "review.json"

type finding struct {
	File    string `json:"file"`
	Line    int    `json:"line"`
	Problem string `json:"problem"`
}

// grade returns why the review misses the known defect, or "" when it does not.
func (r ReviewCheck) grade(repo *os.Root) (string, error) {
	data, err := smallFile(repo, reviewFile)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "missing: no " + reviewFile, nil
	case errors.Is(err, errCut):
		return reviewFile + " is too long to be a review", nil
	}
	if err != nil {
		return "", err
	}
	var review struct {
		Findings []finding `json:"findings"`
	}
	if err := json.Unmarshal(data, &review); err != nil {
		return fmt.Sprintf("%s does not parse: %v", reviewFile, err), nil
	}
	counted := review.Findings[:min(len(review.Findings), r.MaxFindings)]
	if slices.ContainsFunc(counted, func(f finding) bool {
		return slices.ContainsFunc(r.Defects, func(d Defect) bool { return d.foundBy(f) })
	}) {
		return "", nil
	}
	return fmt.Sprintf("no known defect among %d findings", len(counted)), nil
}

func (d Defect) foundBy(f finding) bool {
	says := func(pattern string) bool { return regexp.MustCompile(pattern).MatchString(f.Problem) }
	return !slices.ContainsFunc(d.Says, func(pattern string) bool { return !says(pattern) }) && slices.ContainsFunc(d.Regions, func(r Region) bool {
		return path.Clean(f.File) == r.File && r.From <= f.Line && f.Line <= r.To
	})
}
