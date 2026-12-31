package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/vbonnet/dear-agent/internal/safegit"
)

// DefaultPauseVariable is the GitHub Actions repository variable that pauses
// the loop from anywhere (phone, web, another machine) without touching the
// host: `gh variable set MERGELOOP_PAUSED --body true`.
const DefaultPauseVariable = "MERGELOOP_PAUSED"

// DefaultPauseLabel is the label that pauses the loop from anywhere, also in a
// cloud session: put it on any open issue or pull request.
const DefaultPauseLabel = "mergeloop-paused"

// repoLabelPause is the remote kill switch that every session can read (MLC-27).
type repoLabelPause struct {
	repo  string
	name  string
	fetch func(ctx context.Context, args []string) ([]byte, error)
}

func newRepoLabelPause(repo, name string) *repoLabelPause {
	return &repoLabelPause{repo: repo, name: name, fetch: func(ctx context.Context, args []string) ([]byte, error) {
		return ghJSON(ctx, 30*time.Second, args)
	}}
}

func (p *repoLabelPause) Paused(ctx context.Context) (bool, string, error) {
	if p == nil || p.name == "" {
		return false, "", nil
	}
	if strings.Contains(p.name, ",") {
		return false, "", fmt.Errorf("the pause label %q has a comma, which GitHub reads as two labels", p.name)
	}
	out, err := p.fetch(ctx, []string{"api",
		fmt.Sprintf("repos/%s/issues?state=open&per_page=1&labels=%s", p.repo, url.QueryEscape(p.name))})
	if err != nil {
		return false, "", fmt.Errorf("looking for the label %s: %w", p.name, err)
	}
	var holders []struct {
		Number int `json:"number"`
	}
	if err := json.Unmarshal(out, &holders); err != nil {
		return false, "", fmt.Errorf("parsing the holders of the label %s: %w", p.name, err)
	}
	if holders == nil {
		return false, "", fmt.Errorf("looking for the label %s: reply has no list", p.name)
	}
	if len(holders) > 0 {
		return true, fmt.Sprintf("label %s is on #%d", p.name, holders[0].Number), nil
	}
	return false, "", nil
}

// repoVariablePause is the remote kill switch (MLC-20). A missing variable
// means "not paused"; any other read failure is returned so the driver fails
// closed rather than merging on an unknown switch state.
type repoVariablePause struct {
	repo string
	name string
	// others names the switches in use that a cloud session can read.
	others []string
	fetch  func(ctx context.Context, args []string) ([]byte, error)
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
	if safegit.RESTOnlySession() {
		// The session refuses every Actions variable, so nothing here can tell
		// whether the switch is on. Running anyway has to be a person's choice.
		if len(p.others) == 0 {
			return false, "", fmt.Errorf("a cloud session may not read the repo variable %s, and no other switch is on; set --pause-label or --pause-file, so that something can stop the loop", p.name)
		}
		return false, "", fmt.Errorf("a cloud session may not read the repo variable %s; to rely on %s instead, pass --pause-variable=", p.name, strings.Join(p.others, " and "))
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
