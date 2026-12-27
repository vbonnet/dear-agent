package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// DefaultPauseVariable is the GitHub Actions repository variable that pauses
// the loop from anywhere (phone, web, another machine) without touching the
// host: `gh variable set MERGELOOP_PAUSED --body true`.
const DefaultPauseVariable = "MERGELOOP_PAUSED"

// repoVariablePause is the remote kill switch (MLC-20). A missing variable
// means "not paused"; any other read failure is returned so the driver fails
// closed rather than merging on an unknown switch state.
type repoVariablePause struct {
	repo  string
	name  string
	fetch func(ctx context.Context, args []string) ([]byte, error)
}

func newRepoVariablePause(repo, name string) *repoVariablePause {
	return &repoVariablePause{repo: repo, name: name, fetch: func(ctx context.Context, args []string) ([]byte, error) {
		return ghJSON(ctx, 30*time.Second, args)
	}}
}

func (p *repoVariablePause) Paused(ctx context.Context) (bool, string, error) {
	if p == nil || p.name == "" {
		return false, "", nil
	}
	out, err := p.fetch(ctx, []string{"api", fmt.Sprintf("repos/%s/actions/variables/%s", p.repo, p.name)})
	if err != nil {
		if strings.Contains(err.Error(), "HTTP 404") {
			return false, "", nil
		}
		return false, "", fmt.Errorf("reading repo variable %s: %w", p.name, err)
	}
	var v struct {
		Value string `json:"value"`
	}
	if err := json.Unmarshal(out, &v); err != nil {
		return false, "", fmt.Errorf("parsing repo variable %s: %w", p.name, err)
	}
	if pauseValueEngaged(v.Value) {
		return true, fmt.Sprintf("repo variable %s=%s", p.name, strings.TrimSpace(v.Value)), nil
	}
	return false, "", nil
}

// pauseValueEngaged reports whether a variable value turns the switch on.
// Anything else (including "false", "0" and "") leaves the loop running, so
// the switch can be released by editing the value as well as deleting it.
func pauseValueEngaged(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true", "yes", "on", "paused":
		return true
	}
	return false
}
